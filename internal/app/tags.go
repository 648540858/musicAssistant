package app

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
)

func beUint32(b []byte) uint32 {
	if len(b) < 4 {
		return 0
	}
	return (uint32(b[0]) << 24) | (uint32(b[1]) << 16) | (uint32(b[2]) << 8) | uint32(b[3])
}

func beUint16(b []byte) uint16 {
	if len(b) < 2 {
		return 0
	}
	return (uint16(b[0]) << 8) | uint16(b[1])
}

func leUint32(b []byte) uint32 {
	if len(b) < 4 {
		return 0
	}
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func leUint64(b []byte) uint64 {
	return uint64(leUint32(b)) | (uint64(leUint32(b[4:8])) << 32)
}

func beU64(v uint64) []byte {
	return []byte{byte((v >> 56) & 0xFF), byte((v >> 48) & 0xFF), byte((v >> 40) & 0xFF), byte((v >> 32) & 0xFF), byte((v >> 24) & 0xFF), byte((v >> 16) & 0xFF), byte((v >> 8) & 0xFF), byte(v & 0xFF)}
}

func beU32(v uint32) []byte {
	return []byte{byte((v >> 24) & 0xFF), byte((v >> 16) & 0xFF), byte((v >> 8) & 0xFF), byte(v & 0xFF)}
}

func beU16(v uint16) []byte {
	return []byte{byte((v >> 8) & 0xFF), byte(v & 0xFF)}
}

func leU32(v uint32) []byte {
	return []byte{byte(v & 0xFF), byte((v >> 8) & 0xFF), byte((v >> 16) & 0xFF), byte((v >> 24) & 0xFF)}
}

func leU64(v uint64) []byte {
	out := leU32(uint32(v & 0xFFFFFFFF))
	out = append(out, leU32(uint32((v>>32)&0xFFFFFFFF))...)
	return out
}

func syncsafe(b []byte) uint32 {
	var v uint32
	for i := 0; i < 4 && i < len(b); i++ {
		v = (v << 7) | (uint32(b[i]) & 0x7F)
	}
	return v
}

func syncsafeBytes(n uint32) []byte {
	return []byte{byte((n >> 21) & 0x7F), byte((n >> 14) & 0x7F), byte((n >> 7) & 0x7F), byte(n & 0x7F)}
}

func formatName(p string) string {
	e := strings.ToLower(path.Ext(p))
	if e == ".mp3" {
		return "mp3"
	}
	if e == ".flac" {
		return "flac"
	}
	if e == ".ogg" || e == ".oga" {
		return "ogg"
	}
	if e == ".m4a" || e == ".m4b" || e == ".m4p" || e == ".mp4" {
		return "m4a"
	}
	if e == ".wav" {
		return "wav"
	}
	if e == ".dsf" {
		return "dsf"
	}
	if e == ".dff" {
		return "dff"
	}
	if e == ".ape" {
		return "ape"
	}
	if e == ".wma" {
		return "wma"
	}
	if e == ".aif" || e == ".aiff" {
		return "aiff"
	}
	return strings.TrimLeft(e, ".")
}

func supportedFormat(p string) bool {
	f := formatName(p)
	return f == "mp3" || f == "flac" || f == "m4a" || f == "ogg" || f == "wav" || f == "dsf" || f == "dff" || f == "ape" || f == "wma" || f == "aiff"
}

// leadingID3TagLen 返回 ID3v2 标签的总长度（含 10 字节头与可选 footer），
// 不是 ID3 开头或长度非法时返回 0。只需传入文件开头的 10 个字节即可。
func leadingID3TagLen(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" || b[3] == 0xFF {
		return 0
	}
	n := int(syncsafe(b[6:10])) + 10
	if b[3] == 4 && b[5]&0x10 != 0 {
		n += 10
	}
	if n < 10 || n > 128*1024*1024 {
		return 0
	}
	return n
}

// detectAudioMagic 根据文件头魔数识别音频容器格式；无法识别时返回空串。
func detectAudioMagic(b []byte) string {
	if len(b) >= 4 {
		switch string(b[:4]) {
		case "fLaC":
			return "flac"
		case "OggS":
			return "ogg"
		case "DSD ":
			return "dsf"
		case "MAC ":
			return "ape"
		case "FRM8":
			return "dff"
		case "RIFF":
			if len(b) >= 12 && string(b[8:12]) == "WAVE" {
				return "wav"
			}
		case "FORM":
			if len(b) >= 12 && (string(b[8:12]) == "AIFF" || string(b[8:12]) == "AIFC") {
				return "aiff"
			}
		}
	}
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		return "m4a"
	}
	if len(b) >= 8 && b[0] == 0x30 && b[1] == 0x26 && b[2] == 0xB2 && b[3] == 0x75 &&
		b[4] == 0x8E && b[5] == 0x66 && b[6] == 0xCF && b[7] == 0x11 {
		return "wma"
	}
	if len(b) >= 2 && b[0] == 0xFF && b[1]&0xE0 == 0xE0 {
		return "mp3"
	}
	return ""
}

// contentFormat 优先根据文件头判断真实容器格式，处理扩展名与实际内容不符
// 的文件（例如实际为 MP3 却命名为 .flac），避免读写元数据失败；无法识别
// 时回退到扩展名判断。
func contentFormat(p string) string {
	ext := formatName(p)
	f, err := os.Open(p)
	if err != nil {
		return ext
	}
	defer f.Close()
	var head [16]byte
	n, _ := io.ReadFull(f, head[:])
	if m := detectAudioMagic(head[:n]); m != "" {
		return m
	}
	if tagLen := leadingID3TagLen(head[:n]); tagLen > 0 {
		var after [16]byte
		an, _ := f.ReadAt(after[:], int64(tagLen))
		if m := detectAudioMagic(after[:an]); m != "" {
			return m
		}
		// 只有 ID3 标签时：原本就允许前置 ID3 的扩展名保持原判断，
		// 其余按 MP3 处理。
		switch ext {
		case "dsf", "dff", "ape":
			return ext
		}
		return "mp3"
	}
	return ext
}

type ID3Info struct {
	HeaderSize                                    int
	V1                                            bool
	V1Title, V1Artist, V1Album, V1Year, V1Comment string
	Frames                                        []ID3Frame
}

type ID3Frame struct {
	ID   string
	Data []byte
}

func parseID3(data []byte) ID3Info {
	info := ID3Info{}
	if len(data) >= 128 && string(data[len(data)-128:len(data)-125]) == "TAG" {
		t := data[len(data)-128:]
		info.V1 = true
		info.V1Title = trimTagString(string(t[0:30]))
		info.V1Artist = trimTagString(string(t[30:60]))
		info.V1Album = trimTagString(string(t[60:90]))
		info.V1Year = trimTagString(string(t[90:94]))
		info.V1Comment = trimTagString(string(t[94:124]))
	}
	if len(data) < 10 || string(data[0:3]) != "ID3" {
		return info
	}
	if data[3] == 0xFF {
		return info
	}
	tagSize := syncsafe(data[6:10])
	if int(tagSize)+10 > len(data) {
		return info
	}
	info.HeaderSize = int(tagSize) + 10
	i := 10
	end := info.HeaderSize
	if data[3] == 2 {
		// ID3v2.2: 3-byte frame IDs, 3-byte big-endian sizes, 6-byte headers.
		for i+6 <= end {
			rawID := string(data[i : i+3])
			if rawID == "" || rawID[0] == 0 {
				break
			}
			fs := int(uint32(data[i+3])<<16 | uint32(data[i+4])<<8 | uint32(data[i+5]))
			if i+6+fs > len(data) {
				break
			}
			body := data[i+6 : i+6+fs]
			if rawID == "PIC" {
				// v2.2 picture frames use a different layout than APIC; locate
				// the image by magic bytes and re-encode it as an APIC frame.
				if img, mime := extractImageBytes(body); len(img) > 0 {
					info.Frames = append(info.Frames, encodeID3APICFrame(img, mime))
				}
			} else if rawID == "ULT" && len(body) >= 4 {
				// v2.2 lyric frames carry no descriptor field; insert an empty
				// descriptor terminator so the v2.3 USLT parser can read them.
				fixed := make([]byte, 0, len(body)+2)
				fixed = append(fixed, body[:4]...)
				if body[0] == 1 || body[0] == 2 {
					fixed = append(fixed, 0, 0) // UTF-16 empty-descriptor terminator
				} else {
					fixed = append(fixed, 0) // Latin-1 empty-descriptor terminator
				}
				fixed = append(fixed, body[4:]...)
				info.Frames = append(info.Frames, ID3Frame{ID: "USLT", Data: fixed})
			} else if id2 := normalizeID3v22FrameID(rawID); id2 != "" {
				info.Frames = append(info.Frames, ID3Frame{ID: id2, Data: body})
			}
			i += 6 + fs
		}
	} else {
		for i+10 <= end {
			id := string(data[i : i+4])
			if id == "" || id[0] == 0 {
				break
			}
			var fs int
			if data[3] == 4 {
				fs = int(syncsafe(data[i+4 : i+8]))
			} else {
				fs = int(beUint32(data[i+4 : i+8]))
			}
			if fs < 0 || i+10+fs > len(data) {
				break
			}
			info.Frames = append(info.Frames, ID3Frame{ID: id, Data: data[i+10 : i+10+fs]})
			i += 10 + fs
		}
	}
	return info
}

// normalizeID3v22FrameID maps ID3v2.2 three-character frame IDs to their
// ID3v2.3/2.4 equivalents so the rest of the parser can stay version-agnostic.
func normalizeID3v22FrameID(id string) string {
	switch id {
	case "TT2":
		return "TIT2"
	case "TP1":
		return "TPE1"
	case "TPM":
		return "TPE2"
	case "TPA":
		return "TPOS"
	case "TAL":
		return "TALB"
	case "TRK":
		return "TRCK"
	case "TYE":
		return "TDRC"
	case "TCO":
		return "TCON"
	case "COM":
		// iTunes-style comment frames use the same layout as v2.3 COMM.
		return "COMM"
	}
	return ""
}

func textFrameValue(f ID3Frame) string {
	if len(f.Data) == 0 {
		return ""
	}
	enc := f.Data[0]
	b := f.Data[1:]
	if enc == 1 {
		return decodeUTF16(b)
	}
	if enc == 2 {
		return decodeUTF16BE(b)
	}
	return trimTagString(string(b))
}

type USLTParts struct {
	Lang string
	Desc string
	Text string
}

func parseUSLT(f ID3Frame) USLTParts {
	if len(f.Data) == 0 {
		return USLTParts{}
	}
	enc := f.Data[0]
	if len(f.Data) < 4 {
		return USLTParts{}
	}
	lang := trimTagString(string(f.Data[1:4]))
	rest := f.Data[4:]
	if enc == 1 || enc == 2 {
		nul := bytesIndexOfUTF16(rest, enc == 1)
		if nul >= 0 {
			desc := decodeUTF16(rest[:nul])
			text := decodeUTF16(rest[nul+2:])
			return USLTParts{Lang: lang, Desc: desc, Text: text}
		}
		// Tolerate files written by older versions which used a single zero
		// byte as the empty-descriptor terminator before a UTF-16 BOM.
		if len(rest) >= 3 && rest[0] == 0 && (rest[1] == 0xFE || rest[1] == 0xFF || rest[1] == 0x00) {
			return USLTParts{Lang: lang, Text: decodeUTF16(rest[1:])}
		}
		if len(rest) >= 2 && (rest[0] == 0xFE || rest[0] == 0xFF) {
			return USLTParts{Lang: lang, Text: decodeUTF16(rest)}
		}
	} else {
		nul := bytesIndexOfByte(rest, 0)
		if nul >= 0 {
			desc := trimTagString(string(rest[:nul]))
			text := trimTagString(string(rest[nul+1:]))
			return USLTParts{Lang: lang, Desc: desc, Text: text}
		}
	}
	return USLTParts{Lang: lang, Text: trimTagString(string(rest))}
}

func parseAPIC(f ID3Frame) ([]byte, string) {
	if len(f.Data) == 0 {
		return nil, ""
	}
	enc := f.Data[0]
	after := f.Data[1:]
	mimeEnd := bytesIndexOfByte(after, 0)
	if mimeEnd < 0 {
		return nil, ""
	}
	mime := trimTagString(string(after[:mimeEnd]))
	pos := 1 + mimeEnd + 1 // skip encoding byte + mime + terminator
	if pos+1 > len(f.Data) {
		return nil, ""
	}
	pos++ // picture type
	var descEnd int
	if enc == 1 || enc == 2 {
		descEnd = bytesIndexOfUTF16(f.Data[pos:], enc == 1)
		if descEnd < 0 {
			return nil, ""
		}
		pos += descEnd + 2
	} else {
		descEnd = bytesIndexOfByte(f.Data[pos:], 0)
		if descEnd < 0 {
			return nil, ""
		}
		pos += descEnd + 1
	}
	if pos >= len(f.Data) {
		return nil, ""
	}
	img := f.Data[pos:]
	if len(img) > 0 {
		return img, mime
	}
	return nil, ""
}

func trimTagString(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\u0000", ""))
}

func bytesIndexOfByte(b []byte, c byte) int {
	for i := 0; i < len(b); i++ {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func bytesIndexOfUTF16(b []byte, le bool) int {
	if le {
		for i := 0; i+1 < len(b); i += 2 {
			if b[i] == 0 && b[i+1] == 0 {
				return i
			}
		}
	} else {
		for i := 0; i+1 < len(b); i += 2 {
			if b[i] == 0 && b[i+1] == 0 {
				return i
			}
		}
	}
	return -1
}

func extractImageBytes(b []byte) ([]byte, string) {
	type sig struct {
		bytes []byte
		mime  string
	}
	sigs := []sig{
		{[]byte{0xFF, 0xD8, 0xFF}, "image/jpeg"},
		{[]byte{0x89, 0x50, 0x4E, 0x47}, "image/png"},
		{[]byte{0x47, 0x49, 0x46, 0x38}, "image/gif"},
		{[]byte{'R', 'I', 'F', 'F'}, "image/webp"},
	}
	bestIdx := -1
	bestMime := ""
	for _, sg := range sigs {
		idx := bytesIndexOfBytes(b, sg.bytes)
		if idx < 0 {
			continue
		}
		if sg.mime == "image/webp" {
			if len(b) < idx+12 || string(b[idx+8:idx+12]) != "WEBP" {
				continue
			}
		}
		if bestIdx < 0 || idx < bestIdx {
			bestIdx = idx
			bestMime = sg.mime
		}
	}
	if bestIdx >= 0 {
		return b[bestIdx:], bestMime
	}
	return nil, ""
}

func bytesIndexOfBytes(haystack []byte, needle []byte) int {
	if len(needle) == 0 {
		return -1
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		ok := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func readMP3(p string) (Tag, float64, error) {
	f, err := os.Open(p)
	if err != nil {
		return Tag{}, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Tag{}, 0, err
	}
	size := st.Size()
	info := ID3Info{}
	var hdr [10]byte
	n, _ := f.ReadAt(hdr[:], 0)
	if n >= 10 && string(hdr[:3]) == "ID3" && hdr[3] != 0xFF {
		tagSize := int(syncsafe(hdr[6:10]))
		total := 10 + tagSize
		if int64(total) > size {
			total = int(size)
		}
		if total > 128*1024*1024 {
			total = 128 * 1024 * 1024
		}
		tag := make([]byte, total)
		if _, err := f.ReadAt(tag, 0); err != nil && err != io.EOF {
			return Tag{}, 0, err
		}
		info = parseID3(tag)
	}
	if size >= 128 {
		var tail [128]byte
		if _, err := f.ReadAt(tail[:], size-128); err == nil && string(tail[:3]) == "TAG" {
			info.V1 = true
			info.V1Title = trimTagString(string(tail[3:33]))
			info.V1Artist = trimTagString(string(tail[33:63]))
			info.V1Album = trimTagString(string(tail[63:93]))
			info.V1Year = trimTagString(string(tail[93:97]))
			info.V1Comment = trimTagString(string(tail[97:127]))
		}
	}
	tag := Tag{}
	seenID3 := map[string]bool{}
	for _, f := range info.Frames {
		if indexManaged(f.ID) >= 0 {
			seenID3[f.ID] = true
		}
		if f.ID == "TIT2" {
			tag.Title = textFrameValue(f)
		} else if f.ID == "TPE1" {
			tag.Artist = textFrameValue(f)
		} else if f.ID == "TALB" {
			tag.Album = textFrameValue(f)
		} else if f.ID == "TDRC" {
			tag.Year = parseYear(textFrameValue(f))
		} else if f.ID == "TYER" {
			tag.Year = parseYear(textFrameValue(f))
		} else if f.ID == "TRCK" {
			tag.Track = textFrameValue(f)
		} else if f.ID == "TPOS" {
			tag.Disc = textFrameValue(f)
		} else if f.ID == "USLT" {
			u := parseUSLT(f)
			if tag.Lyrics == "" && u.Text != "" {
				tag.Lyrics = u.Text
			}
		} else if f.ID == "APIC" {
			img, mime := parseAPIC(f)
			if len(img) > 0 {
				tag.Cover = img
				tag.CoverMime = mime
			}
		}
	}
	if tag.Title == "" {
		tag.Title = info.V1Title
	}
	if tag.Artist == "" {
		tag.Artist = info.V1Artist
	}
	if tag.Album == "" {
		tag.Album = info.V1Album
	}
	if tag.Year == "" {
		tag.Year = info.V1Year
	}
	dur := 0.0
	if size > int64(info.HeaderSize) {
		audioBytes := size - int64(info.HeaderSize)
		if info.V1 && audioBytes > 128 {
			audioBytes -= 128
		}
		n := int64(256 * 1024)
		if n > size-int64(info.HeaderSize) {
			n = size - int64(info.HeaderSize)
		}
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, int64(info.HeaderSize)); err == nil || err == io.EOF {
			dur = parseMP3Duration(buf, audioBytes)
		}
	}
	tag.SupportedWrite = true
	return tag, dur, nil
}

func writeMP3(p string, tags Tag) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	info := parseID3(data)
	audioStart := info.HeaderSize
	audioEnd := len(data)
	if info.V1 && audioEnd >= 128 {
		audioEnd -= 128
	}
	audio := data[audioStart:audioEnd]
	id3 := buildID3(planID3Frames(info.Frames, tags))
	out := append(id3, audio...)
	return writeTempRename(p, out)
}

// planID3Frames merges existing frames with the fields of tags: frames whose
// IDs are managed and being overwritten are dropped, everything else is kept,
// and new frames are appended for every non-empty field.
func planID3Frames(oldFrames []ID3Frame, tags Tag) []ID3Frame {
	replaced := map[string]bool{}
	if tags.Exact {
		for _, id := range []string{"TIT2", "TPE1", "TPE2", "TALB", "TOLB", "TYER", "TDRC", "TRCK", "TPOS", "USLT", "APIC"} {
			replaced[id] = true
		}
	}
	if tags.Title != "" {
		replaced["TIT2"] = true
	}
	if tags.Artist != "" {
		replaced["TPE1"] = true
		replaced["TPE2"] = true
	}
	if tags.Album != "" {
		replaced["TALB"] = true
		replaced["TOLB"] = true
	}
	if tags.Year != "" {
		replaced["TYER"] = true
		replaced["TDRC"] = true
	}
	if tags.Track != "" {
		replaced["TRCK"] = true
	}
	if tags.Disc != "" {
		replaced["TPOS"] = true
	}
	if tags.Lyrics != "" {
		replaced["USLT"] = true
	}
	if len(tags.Cover) > 0 {
		replaced["APIC"] = true
	}
	frames := []ID3Frame{}
	for _, f := range oldFrames {
		if !replaced[f.ID] {
			frames = append(frames, f)
		}
	}
	if tags.Title != "" {
		frames = append(frames, encodeID3TextFrame("TIT2", tags.Title))
	}
	if tags.Artist != "" {
		frames = append(frames, encodeID3TextFrame("TPE1", tags.Artist))
	}
	if tags.Album != "" {
		frames = append(frames, encodeID3TextFrame("TALB", tags.Album))
	}
	if tags.Year != "" {
		frames = append(frames, encodeID3TextFrame("TYER", parseYear(tags.Year)))
		frames = append(frames, encodeID3TextFrame("TDRC", parseYear(tags.Year)))
	}
	if tags.Track != "" {
		frames = append(frames, encodeID3TextFrame("TRCK", tags.Track))
	}
	if tags.Disc != "" {
		frames = append(frames, encodeID3TextFrame("TPOS", tags.Disc))
	}
	if tags.Lyrics != "" {
		frames = append(frames, encodeID3USLTFrame(tags.Lyrics))
	}
	if len(tags.Cover) > 0 {
		frames = append(frames, encodeID3APICFrame(tags.Cover, firstNonEmpty(tags.CoverMime, "image/jpeg")))
	}
	return frames
}

func managedID3() string {
	return "TIT2,TPE1,TALB,TYER,TDRC,TRCK,TPOS,USLT,APIC,TPE2,TOLB"
}

func indexManaged(id string) int {
	for _, s := range strings.Split(managedID3(), ",") {
		if s == id {
			return 1
		}
	}
	return -1
}

func encodeID3TextFrame(id string, value string) ID3Frame {
	if value == "" {
		return ID3Frame{}
	}
	body, enc := encodeID3Text(value)
	return ID3Frame{ID: id, Data: append([]byte{enc}, body...)}
}

func encodeID3USLTFrame(text string) ID3Frame {
	body, enc := encodeID3Text(text)
	prefix := []byte{enc, 'x', 'x', 'x'}
	if enc == 1 || enc == 2 {
		// Descriptor is an empty UTF-16 string with BOM and a 2-byte terminator.
		prefix = append(prefix, 0xFE, 0xFF, 0, 0)
	} else {
		prefix = append(prefix, 0)
	}
	return ID3Frame{ID: "USLT", Data: append(prefix, body...)}
}

func encodeID3APICFrame(img []byte, mime string) ID3Frame {
	if strings.TrimSpace(mime) == "" {
		mime = guessImageMime(img)
	}
	if strings.TrimSpace(mime) == "" {
		mime = "image/jpeg"
	}
	mimeB := []byte(mime)
	data := []byte{0}
	data = append(data, mimeB...)
	data = append(data, 0)
	data = append(data, 2)
	data = append(data, 0)
	data = append(data, img...)
	return ID3Frame{ID: "APIC", Data: data}
}

func buildID3(frames []ID3Frame) []byte {
	if len(frames) == 0 {
		return []byte{}
	}
	body := []byte{}
	for _, f := range frames {
		if len(f.ID) == 0 {
			continue
		}
		if f.Data == nil {
			continue
		}
		id := []byte(f.ID)
		for len(id) < 4 {
			id = append(id, 0)
		}
		id = id[:4]
		body = append(body, id...)
		body = append(body, beU32(uint32(len(f.Data)))...)
		body = append(body, 0, 0)
		body = append(body, f.Data...)
	}
	if len(body) == 0 {
		return []byte{}
	}
	return append(append([]byte{'I', 'D', '3', 3, 0, 0}, syncsafeBytes(uint32(len(body)))...), body...)
}

// mp3FrameBitrateKbps 解析 MPEG 音频帧头中的码率（kbps），无法解析时返回 0。
func mp3FrameBitrateKbps(b1, b2 byte) int {
	idx := int((b2 >> 4) & 0x0F)
	if idx == 0 || idx == 15 {
		return 0
	}
	version := (b1 >> 3) & 0x03 // 3=MPEG1, 2=MPEG2, 0=MPEG2.5
	layer := (b1 >> 1) & 0x03   // 3=Layer I, 2=Layer II, 1=Layer III
	var table []int
	if version == 3 {
		switch layer {
		case 3:
			table = []int{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448}
		case 2:
			table = []int{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}
		default:
			table = []int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}
		}
	} else {
		if layer == 3 {
			table = []int{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256}
		} else {
			table = []int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}
		}
	}
	if idx >= len(table) {
		return 0
	}
	return table[idx]
}

func parseMP3Duration(audio []byte, totalBytes int64) float64 {
	if len(audio) < 16 || totalBytes <= 0 {
		return 0
	}
	idx := bytesIndexOfBytes(audio, []byte{0xFF, 0xFB})
	if idx < 0 {
		idx = bytesIndexOfBytes(audio, []byte{0xFF, 0xF7})
	}
	if idx < 0 || idx+4 > len(audio) {
		return 0
	}
	bitrateK := mp3FrameBitrateKbps(audio[idx+1], audio[idx+2])
	if bitrateK <= 0 {
		return 0
	}
	bytesPerSec := float64(bitrateK * 1000 / 8)
	return float64(totalBytes) / bytesPerSec
}

type FLACFrame struct {
	Type    int
	Last    bool
	Payload []byte
}

func parseFLACFrames(data []byte) ([]FLACFrame, bool) {
	if len(data) < 4 || string(data[0:4]) != "fLaC" {
		return []FLACFrame{}, false
	}
	frames := []FLACFrame{}
	p := 4
	for p+4 <= len(data) {
		hdr := beUint32(data[p : p+4])
		typ := int((hdr >> 24) & 0x7F)
		last := (hdr & 0x80000000) != 0
		size := int(hdr & 0xFFFFFF)
		if p+4+size > len(data) {
			break
		}
		frames = append(frames, FLACFrame{Type: typ, Last: last, Payload: data[p+4 : p+4+size]})
		p += 4 + size
		if last {
			break
		}
	}
	return frames, true
}

func parseVorbisComments(payload []byte) (map[string]string, bool) {
	out := map[string]string{}
	if len(payload) < 8 {
		return out, false
	}
	pos := 0
	vlen := int(leUint32(payload[pos : pos+4]))
	pos += 4
	if vlen < 0 || pos+vlen+4 > len(payload) {
		return out, false
	}
	pos += vlen
	count := int(leUint32(payload[pos : pos+4]))
	pos += 4
	if count < 0 || count > 1000000 {
		return out, false
	}
	for i := 0; i < count; i++ {
		if pos+4 > len(payload) {
			break
		}
		l := int(leUint32(payload[pos : pos+4]))
		pos += 4
		if l < 0 || pos+l > len(payload) {
			break
		}
		line := string(payload[pos : pos+l])
		pos += l
		eq := strings.Index(line, "=")
		if eq > 0 {
			k := strings.ToUpper(strings.TrimSpace(line[:eq]))
			v := strings.TrimSpace(line[eq+1:])
			out[k] = v
		}
	}
	return out, true
}

func readFLAC(p string) (Tag, float64, error) {
	f, err := os.Open(p)
	if err != nil {
		return Tag{}, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Tag{}, 0, err
	}
	size := st.Size()
	if size < 4 {
		return Tag{}, 0, nil
	}
	var id3hdr [10]byte
	base := int64(0)
	if n, _ := f.ReadAt(id3hdr[:], 0); n >= 10 {
		if l := leadingID3TagLen(id3hdr[:]); l > 0 {
			base = int64(l)
		}
	}
	var sig [4]byte
	if _, err := f.ReadAt(sig[:], base); err != nil || string(sig[:]) != "fLaC" {
		return Tag{}, 0, nil
	}
	off := base + 4
	frames := []FLACFrame{}
	for i := 0; i < 10000 && off+4 <= size; i++ {
		var h [4]byte
		if _, err := f.ReadAt(h[:], off); err != nil {
			break
		}
		hdr := beUint32(h[:])
		typ := int((hdr >> 24) & 0x7F)
		last := (hdr & 0x80000000) != 0
		blen := int64(hdr & 0xFFFFFF)
		off += 4
		if blen < 0 || off+blen > size {
			break
		}
		if blen > 256*1024*1024 {
			break
		}
		payload := make([]byte, blen)
		if blen > 0 {
			if _, err := f.ReadAt(payload, off); err != nil && err != io.EOF {
				break
			}
		}
		frames = append(frames, FLACFrame{Type: typ, Last: last, Payload: payload})
		off += blen
		if last {
			break
		}
	}
	tag := Tag{}
	dur := 0.0
	for _, f := range frames {
		if f.Type == 0 {
			if d := flacStreamInfoDuration(f.Payload); d > 0 {
				dur = d
			}
		} else if f.Type == 4 {
			cm, ok := parseVorbisComments(f.Payload)
			if !ok {
				continue
			}
			tag.Title = firstNonEmpty(tag.Title, cm["TITLE"])
			tag.Artist = firstNonEmpty(tag.Artist, cm["ARTIST"])
			tag.Album = firstNonEmpty(tag.Album, cm["ALBUM"])
			tag.Year = firstNonEmpty(tag.Year, cm["DATE"], cm["ORIGINALDATE"])
			tag.Track = firstNonEmpty(tag.Track, cm["TRACKNUMBER"])
			tag.Disc = firstNonEmpty(tag.Disc, cm["DISCNUMBER"])
			tag.Lyrics = firstNonEmpty(tag.Lyrics, cm["LYRICS"], cm["LOCALLYRICS"])
			pic := cm["METADATA_BLOCK_PICTURE"]
			if pic == "" {
				pic = cm["COVERART"]
			}
			if pic != "" {
				img, mime := extractImageFromMaybeBase64(pic)
				if len(img) > 0 {
					tag.Cover = img
					tag.CoverMime = mime
				}
			}
		} else if f.Type == 6 {
			img, mime := extractImageBytes(f.Payload)
			if len(img) > 0 && len(tag.Cover) == 0 {
				tag.Cover = img
				tag.CoverMime = mime
			}
		}
	}
	tag.SupportedWrite = true
	return tag, dur, nil
}

func writeFLAC(p string, tags Tag) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	base := 0
	if l := leadingID3TagLen(data); l > 0 && l+4 <= len(data) {
		base = l
	}
	frames, ok := parseFLACFrames(data[base:])
	if !ok {
		if len(data) == 0 {
			return fmt.Errorf("文件为空，无法写入 FLAC 元数据")
		}
		return fmt.Errorf("文件不是有效的 FLAC（缺少 fLaC 文件头），无法写入元数据；文件可能已损坏，请重新下载或替换该文件")
	}
	keep := []FLACFrame{}
	oldComments := map[string]string{}
	for _, f := range frames {
		switch f.Type {
		case 4:
			cm, ok := parseVorbisComments(f.Payload)
			if ok {
				for k, v := range cm {
					oldComments[k] = v
				}
			}
		case 6:
			// Rebuilt from tags.Cover into METADATA_BLOCK_PICTURE below to avoid
			// ending up with duplicate picture blocks.
		default:
			keep = append(keep, f)
		}
	}
	commentPayload := buildVorbisCommentPayload(oldComments, tags)
	commentFrame := FLACFrame{Type: 4, Payload: commentPayload}
	all := []FLACFrame{}
	hadComment := false
	for _, f := range keep {
		if f.Type == 4 {
			if hadComment {
				continue
			}
			all = append(all, commentFrame)
			hadComment = true
			continue
		}
		all = append(all, f)
	}
	if !hadComment {
		// Insert the comment block right after STREAMINFO when possible.
		if len(all) > 0 && all[0].Type == 0 {
			all = append([]FLACFrame{all[0], commentFrame}, all[1:]...)
		} else {
			all = append([]FLACFrame{commentFrame}, all...)
		}
	}
	// FLAC requires STREAMINFO to be the first metadata block. Move it to
	// the front to also repair files written by older versions.
	for i, f := range all {
		if f.Type == 0 {
			if i > 0 {
				si := all[i]
				copy(all[1:i+1], all[0:i])
				all[0] = si
			}
			break
		}
	}
	audioStart := base + 4
	for _, f := range frames {
		audioStart += 4 + len(f.Payload)
	}
	out := make([]byte, 0, len(data))
	if base > 0 {
		out = append(out, data[:base]...)
	}
	out = append(out, 'f', 'L', 'a', 'C')
	for i := 0; i < len(all); i++ {
		typ := all[i].Type
		last := (i+1 == len(all))
		size := len(all[i].Payload)
		if size > 0xFFFFFF {
			return fmt.Errorf("FLAC metadata block too large")
		}
		hdr := (uint32(typ&0x7F) << 24) | uint32(size&0xFFFFFF)
		if last {
			hdr = hdr | 0x80000000
		}
		out = append(out, beU32(hdr)...)
		out = append(out, all[i].Payload...)
	}
	if audioStart < len(data) {
		out = append(out, data[audioStart:]...)
	}
	return writeTempRename(p, out)
}

func copyComment(src map[string]string, dst map[string]string, k string) {
	if src[k] != "" {
		dst[k] = src[k]
	}
}

func sortStrings(a []string) {
	sort.Strings(a)
}

func extractImageFromMaybeBase64(s string) ([]byte, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, ""
	}
	raw := base64Decode(s)
	if img, mime := parseFLACPictureBlock(raw); len(img) > 0 {
		return img, mime
	}
	img, mime := extractImageBytes(raw)
	if len(img) > 0 {
		return img, mime
	}
	return nil, ""
}

func base64Decode(s string) []byte {
	s = strings.TrimSpace(s)
	if s == "" {
		return []byte{}
	}
	src := []byte(s)
	n0 := base64.StdEncoding.DecodedLen(len(src))
	dst := make([]byte, n0)
	n, err := base64.StdEncoding.Decode(dst, src)
	if err != nil && n <= 0 {
		return []byte{}
	}
	return dst[:n]
}

func base64EncodeBytes(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	n := base64.StdEncoding.EncodedLen(len(b))
	dst := make([]byte, n)
	base64.StdEncoding.Encode(dst, b)
	return string(dst)
}

func parseFLACPictureBlock(b []byte) ([]byte, string) {
	if len(b) >= 32 {
		typ := int(beUint32(b[0:4]))
		mlen := int(beUint32(b[4:8]))
		if typ >= 0 && typ <= 20 && mlen > 0 && mlen <= 128 && 8+mlen+4 <= len(b) {
			mime := string(b[8 : 8+mlen])
			if strings.HasPrefix(mime, "image/") {
				pos := 8 + mlen
				dlen := int(beUint32(b[pos : pos+4]))
				pos += 4
				if dlen >= 0 && pos+dlen+20 <= len(b) {
					pos += dlen
					ilen := int(beUint32(b[pos+16 : pos+20]))
					pos += 20
					if ilen > 0 && pos+ilen <= len(b) {
						return append([]byte(nil), b[pos:pos+ilen]...), mime
					}
				}
			}
		}
	}
	// Legacy/malformed picture blocks: locate the most plausible image payload.
	img, mime := extractImageBytes(b)
	if len(img) > 0 {
		return append([]byte(nil), img...), mime
	}
	return nil, ""
}

func makePictureBlock(img []byte, mime string) []byte {
	if strings.TrimSpace(mime) == "" {
		mime = guessImageMime(img)
	}
	if strings.TrimSpace(mime) == "" || !strings.HasPrefix(mime, "image/") {
		mime = "image/jpeg"
	}
	mimeB := []byte(mime)
	var out []byte
	out = append(out, beU32(3)...) // front cover
	out = append(out, beU32(uint32(len(mimeB)))...)
	out = append(out, mimeB...)
	out = append(out, beU32(0)...) // empty description
	out = append(out, beU32(0)...) // width
	out = append(out, beU32(0)...) // height
	out = append(out, beU32(0)...) // color depth
	out = append(out, beU32(0)...) // indexed colors
	out = append(out, beU32(uint32(len(img)))...)
	out = append(out, img...)
	return out
}

func guessImageMime(b []byte) string {
	_, mime := extractImageBytes(b)
	if mime == "" {
		return "image/jpeg"
	}
	return mime
}

func readM4A(p string) (Tag, float64, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return Tag{}, 0, err
	}
	tag := Tag{}
	dur := 0.0
	visitAtoms(data, func(id string, payload []byte) {
		if id == "©nam" {
			tag.Title = firstNonEmpty(tag.Title, atomText(payload))
		} else if id == "©art" || id == "©too" {
			tag.Artist = firstNonEmpty(tag.Artist, atomText(payload))
		} else if id == "©alb" {
			tag.Album = firstNonEmpty(tag.Album, atomText(payload))
		} else if id == "cLRC" || id == "cLYR" {
			tag.Lyrics = firstNonEmpty(tag.Lyrics, atomText(payload))
		} else if id == "covr" {
			img, mime := extractImageBytes(payload)
			if len(img) > 0 {
				tag.Cover = img
				tag.CoverMime = mime
			}
		}
	})
	tag.SupportedWrite = true
	return tag, dur, nil
}

func atomText(payload []byte) string {
	if len(payload) > 10 && payload[0] == 0 && payload[1] == 0 {
		return trimTagString(string(payload[10:]))
	}
	return trimTagString(string(payload))
}

func visitAtoms(data []byte, fn func(string, []byte)) {
	parseBoxes(data, 0, len(data), fn)
}

func parseBoxes(data []byte, start int, end int, fn func(string, []byte)) {
	p := start
	for p+8 <= end {
		sz := int(beUint32(data[p : p+4]))
		if sz < 8 || p+sz > end {
			break
		}
		typ := string(data[p+4 : p+8])
		bodyStart := p + 8
		bodyEnd := p + sz
		if typ == "moov" || typ == "trak" || typ == "mdat" || typ == "ilst" || typ == "udta" || typ == "©nam" {
			parseBoxes(data, bodyStart, bodyEnd, fn)
		} else {
			fn(typ, data[bodyStart:bodyEnd])
		}
		p += sz
	}
}

func readOGG(p string) (Tag, float64, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return Tag{}, 0, err
	}
	tag := Tag{}
	idx := bytesIndexOfBytes(data, []byte{0x04, 0x00, 0x00, 0x00})
	if idx >= 0 && idx+4 < len(data) {
		bodyStart := idx + 4
		bodyEnd := bodyStart + int(leUint32(data[idx:idx+4]))
		if bodyEnd > len(data) {
			bodyEnd = len(data)
		}
		cm, ok := parseVorbisComments(data[bodyStart:bodyEnd])
		if ok {
			tag.Title = firstNonEmpty(tag.Title, cm["TITLE"])
			tag.Artist = firstNonEmpty(tag.Artist, cm["ARTIST"])
			tag.Album = firstNonEmpty(tag.Album, cm["ALBUM"])
			tag.Year = firstNonEmpty(tag.Year, cm["DATE"])
			tag.Track = firstNonEmpty(tag.Track, cm["TRACKNUMBER"])
			tag.Disc = firstNonEmpty(tag.Disc, cm["DISCNUMBER"])
			tag.Lyrics = firstNonEmpty(tag.Lyrics, cm["LYRICS"])
			pic := cm["METADATA_BLOCK_PICTURE"]
			if pic == "" {
				pic = cm["COVERART"]
			}
			if pic != "" {
				img, mime := extractImageFromMaybeBase64(pic)
				if len(img) > 0 {
					tag.Cover = img
					tag.CoverMime = mime
				}
			}
		}
	}
	tag.SupportedWrite = true
	return tag, 0, nil
}

func safeReadSongFile(p string) (tag Tag, dur float64, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("读取标签异常: %v", rec)
		}
	}()
	return readSongFile(p)
}

func readSongFile(p string) (Tag, float64, error) {
	f := contentFormat(p)
	if f == "mp3" {
		return readMP3(p)
	}
	if f == "flac" {
		return readFLAC(p)
	}
	if f == "m4a" {
		return readM4A(p)
	}
	if f == "ogg" {
		return readOGG(p)
	}
	if f == "dsf" {
		if hasLeadingID3(p) {
			tag, _, err := readMP3(p)
			return tag, dsfFileDuration(p), err
		}
		return readDSFStandard(p)
	}
	if f == "dff" {
		if hasLeadingID3(p) {
			tag, _, err := readMP3(p)
			return tag, dffFileDuration(p), err
		}
		return Tag{SupportedWrite: false}, dffFileDuration(p), nil
	}
	if f == "ape" {
		if hasLeadingID3(p) {
			return readMP3(p)
		}
		return Tag{SupportedWrite: false}, 0, nil
	}
	if f == "wma" {
		return readWMA(p)
	}
	if f == "aiff" {
		return readAIFF(p)
	}
	return Tag{}, 0, nil
}

func applyTagsFile(p string, tags Tag) error {
	f := contentFormat(p)
	if f == "mp3" {
		return writeMP3(p, tags)
	}
	if f == "flac" {
		return writeFLAC(p, tags)
	}
	if f == "ogg" {
		return writeOGG(p, tags)
	}
	if f == "m4a" {
		return writeM4A(p, tags)
	}
	if f == "dsf" {
		if hasLeadingID3(p) {
			return writeMP3(p, tags)
		}
		return writeDSFStandard(p, tags)
	}
	if f == "dff" || f == "ape" {
		if hasLeadingID3(p) {
			return writeMP3(p, tags)
		}
		return fmt.Errorf("unsupported %s layout (no leading ID3 tag)", f)
	}
	if f == "wma" {
		return writeWMA(p, tags)
	}
	if f == "aiff" {
		return writeAIFF(p, tags)
	}
	return fmt.Errorf("write tags not implemented for %s", f)
}

func buildVorbisCommentPayload(old map[string]string, t Tag) []byte {
	cm := map[string]string{}
	copyKeys(old, cm, []string{"ARTISTSORT", "ALBUMARTISTSORT", "MUSICBRAINZ_ARTISTID", "MUSICBRAINZ_RELEASEGROUPID", "MUSICBRAINZ_RELEASETRACKID", "RELEASETYPE", "ORIGINALDATE"})
	for k, v := range old {
		kk := strings.ToUpper(k)
		managed := false
		if kk == "TITLE" || kk == "ARTIST" || kk == "ALBUM" || kk == "DATE" || kk == "TRACKNUMBER" || kk == "DISCNUMBER" || kk == "LYRICS" || kk == "LOCALLYRICS" || kk == "METADATA_BLOCK_PICTURE" || kk == "COVERART" {
			managed = true
		}
		if !managed && strings.TrimSpace(v) != "" {
			cm[kk] = v
		}
	}
	if t.Title != "" {
		cm["TITLE"] = t.Title
	}
	if t.Artist != "" {
		cm["ARTIST"] = t.Artist
	}
	if t.Album != "" {
		cm["ALBUM"] = t.Album
	}
	if t.Year != "" {
		cm["DATE"] = parseYear(t.Year)
	}
	if t.Track != "" {
		cm["TRACKNUMBER"] = t.Track
	}
	if t.Disc != "" {
		cm["DISCNUMBER"] = t.Disc
	}
	if t.Lyrics != "" {
		cm["LYRICS"] = t.Lyrics
	}
	if len(t.Cover) > 0 {
		pic := makePictureBlock(t.Cover, firstNonEmpty(t.CoverMime, guessImageMime(t.Cover)))
		cm["METADATA_BLOCK_PICTURE"] = base64EncodeBytes(pic)
	}
	keys := []string{}
	for k := range cm {
		keys = append(keys, k)
	}
	sortStrings(keys)
	vendor := []byte("MusicAssistant")
	out := append(leU32(uint32(len(vendor))), vendor...)
	out = append(out, leU32(uint32(len(keys)))...)
	for _, k := range keys {
		entry := []byte(k + "=" + cm[k])
		out = append(out, leU32(uint32(len(entry)))...)
		out = append(out, entry...)
	}
	return out
}

func copyKeys(src map[string]string, dst map[string]string, keys []string) {
	for _, k := range keys {
		if src[k] != "" {
			dst[k] = src[k]
		}
	}
}

func writeOGG(p string, t Tag) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	idx := bytesIndexOfBytes(data, []byte{0x04, 0x00, 0x00, 0x00})
	if idx < 0 || idx+8 > len(data) {
		return fmt.Errorf("ogg comment packet not found")
	}
	packetStart := idx
	lenStart := idx + 4
	packetLen := int(leUint32(data[lenStart : lenStart+4]))
	bodyEnd := lenStart + packetLen
	if bodyEnd > len(data) {
		bodyEnd = len(data)
	}
	old, _ := parseVorbisComments(data[lenStart:bodyEnd])
	bodyBytes := buildVorbisCommentPayload(old, t)
	if len(bodyBytes) == 0 {
		bodyBytes = []byte{0}
	}
	packet := []byte{0x04, 0x00, 0x00, 0x00}
	packet = append(packet, leU32(uint32(len(bodyBytes)))...)
	packet = append(packet, bodyBytes...)
	out := []byte{}
	out = append(out, data[:packetStart]...)
	out = append(out, packet...)
	out = append(out, data[bodyEnd:]...)
	return writeTempRename(p, out)
}

type AtomBox struct {
	Raw     []byte
	ID      string
	Managed bool
}

func parseILSTChildren(data []byte) []AtomBox {
	out := []AtomBox{}
	p := 0
	for p+8 <= len(data) {
		sz := int(beUint32(data[p : p+4]))
		if sz < 8 || p+sz > len(data) {
			break
		}
		id := string(data[p+4 : p+8])
		out = append(out, AtomBox{Raw: data[p : p+sz], ID: id, Managed: isManagedAtom(id)})
		p += sz
	}
	return out
}

func isManagedAtom(id string) bool {
	switch id {
	case "©nam", "©art", "©ART", "©too", "©alb", "©day", "cLYR", "cLRC", "covr", "cTRK", "cDSK":
		return true
	default:
		return false
	}
}

func makeILSTPayload(old []byte, t Tag) []byte {
	out := []byte{}
	for _, a := range parseILSTChildren(old) {
		if !a.Managed {
			out = append(out, a.Raw...)
		}
	}
	if t.Title != "" {
		out = append(out, makeTextAtom("©nam", t.Title)...)
	}
	if t.Artist != "" {
		out = append(out, makeTextAtom("©ART", t.Artist)...)
	}
	if t.Album != "" {
		out = append(out, makeTextAtom("©alb", t.Album)...)
	}
	if t.Year != "" {
		out = append(out, makeTextAtom("©day", parseYear(t.Year))...)
	}
	if t.Track != "" {
		out = append(out, makeTextAtom("cTRK", t.Track)...)
	}
	if t.Disc != "" {
		out = append(out, makeTextAtom("cDSK", t.Disc)...)
	}
	if t.Lyrics != "" {
		out = append(out, makeTextAtom("cLYR", t.Lyrics)...)
	}
	if len(t.Cover) > 0 {
		out = append(out, makeCoverAtom("covr", t.Cover)...)
	}
	return out
}

func makeTextAtom(id string, value string) []byte {
	if value == "" {
		return []byte{}
	}
	body := []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	body = append(body, []byte(value)...)
	data := append(beU32(uint32(8+len(body))), []byte("data")...)
	data = append(data, body...)
	return append(beU32(uint32(8+len(data))), []byte(id)...)
}

func makeCoverAtom(id string, img []byte) []byte {
	if len(img) == 0 {
		return []byte{}
	}
	body := []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	body = append(body, img...)
	data := append(beU32(uint32(8+len(body))), []byte("data")...)
	data = append(data, body...)
	return append(beU32(uint32(8+len(data))), []byte(id)...)
}

func patchM4A(data []byte, t Tag) []byte {
	body := makeILSTPayload([]byte{}, t)
	if bytesIndexOfBytes(data, []byte("ilst")) < 0 {
		if len(body) == 0 {
			return data
		}
		out := data
		out = append(out, beU32(uint32(8+len(body)))...)
		out = append(out, []byte("ilst")...)
		out = append(out, body...)
		return out
	}
	return patchBoxes(data, 0, len(data), t)
}

func patchBoxes(data []byte, start int, end int, t Tag) []byte {
	out := []byte{}
	p := start
	for p+8 <= end {
		sz := int(beUint32(data[p : p+4]))
		if sz < 8 || p+sz > end {
			out = append(out, data[p:end]...)
			break
		}
		typ := string(data[p+4 : p+8])
		bodyStart := p + 8
		bodyEnd := p + sz
		if typ == "ilst" {
			newBody := makeILSTPayload(data[bodyStart:bodyEnd], t)
			out = append(out, beU32(uint32(8+len(newBody)))...)
			out = append(out, []byte("ilst")...)
			out = append(out, newBody...)
		} else if typ == "moov" || typ == "trak" || typ == "udta" {
			newBody := patchBoxes(data, bodyStart, bodyEnd, t)
			out = append(out, beU32(uint32(8+len(newBody)))...)
			out = append(out, []byte(typ)...)
			out = append(out, newBody...)
		} else {
			out = append(out, data[p:p+sz]...)
		}
		p += sz
	}
	if p < end {
		out = append(out, data[p:end]...)
	}
	return out
}

func writeM4A(p string, t Tag) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if len(data) < 12 {
		return fmt.Errorf("m4a file too small")
	}
	out := patchM4A(data, t)
	return writeTempRename(p, out)
}
