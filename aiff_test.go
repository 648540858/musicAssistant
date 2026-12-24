package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf16"
)

type v22Frame struct {
	id   string // 3-character ID3v2.2 frame ID
	data []byte
}

// buildID3v22Tag assembles an ID3v2.2 tag: 3-byte frame IDs, 3-byte
// big-endian sizes, 6-byte frame headers, syncsafe tag size.
func buildID3v22Tag(frames []v22Frame) []byte {
	var body []byte
	for _, fr := range frames {
		id := []byte(fr.id)
		for len(id) < 3 {
			id = append(id, 0)
		}
		body = append(body, id[:3]...)
		body = append(body, byte(len(fr.data)>>16), byte(len(fr.data)>>8), byte(len(fr.data)))
		body = append(body, fr.data...)
	}
	tag := []byte{'I', 'D', '3', 2, 0, 0}
	tag = append(tag, syncsafeBytes(uint32(len(body)))...)
	tag = append(tag, body...)
	return tag
}

func v22TextFrame(id, s string) v22Frame {
	if isASCII(s) {
		return v22Frame{id, append([]byte{0}, []byte(s)...)}
	}
	u := utf16.Encode([]rune(s))
	data := []byte{1, 0xFE, 0xFF}
	for _, c := range u {
		data = append(data, byte(c>>8), byte(c))
	}
	return v22Frame{id, data}
}

// buildTestAIFF assembles a minimal but structurally valid AIFF file:
// FORM AIFF + COMM + SSND + optional trailing ID3 chunk.
func buildTestAIFF(id3 []byte) []byte {
	var body []byte
	body = append(body, []byte("AIFF")...)
	// COMM chunk (18-byte payload).
	comm := make([]byte, 18)
	binary.BigEndian.PutUint16(comm[0:2], 2)
	binary.BigEndian.PutUint32(comm[2:6], 1000)
	binary.BigEndian.PutUint16(comm[6:8], 16)
	comm[8] = 0x40 // 80-bit extended sample rate (44100)
	comm[9] = 0x0E
	body = append(body, []byte("COMM")...)
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(len(comm)))
	body = append(body, sz[:]...)
	body = append(body, comm...)
	// SSND chunk: offset(4) + blockSize(4) + audio bytes.
	audio := make([]byte, 256)
	for i := range audio {
		audio[i] = byte(i*7 + 3)
	}
	ssnd := []byte{0, 0, 0, 0, 0, 0, 0, 0}
	ssnd = append(ssnd, audio...)
	body = append(body, []byte("SSND")...)
	binary.BigEndian.PutUint32(sz[:], uint32(len(ssnd)))
	body = append(body, sz[:]...)
	body = append(body, ssnd...)
	if len(id3) > 0 {
		body = append(body, []byte("ID3 ")...)
		binary.BigEndian.PutUint32(sz[:], uint32(len(id3)))
		body = append(body, sz[:]...)
		body = append(body, id3...)
		if len(id3)&1 == 1 {
			body = append(body, 0) // even-size padding
		}
	}
	out := []byte("FORM")
	out = append(out, beU32(uint32(len(body)))...)
	out = append(out, body...)
	return out
}

type aiiffChunk struct {
	id   string
	data []byte
}

// walkAIFF parses top-level FORM chunks, validating the FORM size field and
// even-size padding. Returns an error via t.Fatalf on malformed structure.
func walkAIFF(t *testing.T, data []byte) []aiiffChunk {
	t.Helper()
	if len(data) < 12 || string(data[:4]) != "FORM" {
		t.Fatalf("not a FORM file: %q", data[:min(12, len(data))])
	}
	formSize := int(beUint32(data[4:8]))
	if 8+formSize != len(data) {
		t.Fatalf("FORM size %d does not match file size %d-8", formSize, len(data))
	}
	end := 8 + formSize
	var chunks []aiiffChunk
	pos := 12
	for pos+8 <= end {
		id := string(data[pos : pos+4])
		csz := int(beUint32(data[pos+4 : pos+8]))
		if pos+8+csz > len(data) {
			t.Fatalf("chunk %q at %d overruns file", id, pos)
		}
		chunks = append(chunks, aiiffChunk{id, append([]byte(nil), data[pos+8:pos+8+csz]...)})
		if csz&1 == 1 {
			// Some real-world files omit the padding byte at EOF; tolerate that.
			if pos+8+csz < len(data) && data[pos+8+csz] != 0 {
				t.Errorf("chunk %q at %d: odd size without zero padding byte", id, pos)
			}
		}
		pos += 8 + csz + (csz & 1)
	}
	// Some real-world files omit the padding byte of the final odd-sized
	// chunk at EOF, so tolerate ending one byte past the FORM size.
	if pos != end && pos != end+1 {
		t.Errorf("chunk walk ended at %d, expected %d", pos, end)
	}
	return chunks
}

func chunkByid(chunks []aiiffChunk, id string) ([]byte, bool) {
	for _, c := range chunks {
		if c.id == id {
			return c.data, true
		}
	}
	return nil, false
}

func TestParseID3v22(t *testing.T) {
	tag := buildID3v22Tag([]v22Frame{
		v22TextFrame("TT2", "Let You Go"),
		v22TextFrame("TP1", "薛之谦"),
		v22TextFrame("TAL", "深深爱过你"),
		v22TextFrame("TYE", "2008"),
		v22TextFrame("TRK", "3/9"),
		v22TextFrame("TPA", "1/1"),
		v22TextFrame("TCO", "Pop"),
		{"ULT", append([]byte{0, 'e', 'n', 'g'}, []byte("old lyrics")...)},
		{"COM", append([]byte{0, 'e', 'n', 'g'}, []byte("iTunPGAP\x000")...)},
	})
	info := parseID3(tag)
	got := map[string]string{}
	var lyrics string
	var hasComm bool
	for _, f := range info.Frames {
		got[f.ID] = textFrameValue(f)
		switch f.ID {
		case "USLT":
			lyrics = parseUSLT(f).Text
		case "COMM":
			hasComm = true
		}
	}
	if got["TIT2"] != "Let You Go" {
		t.Errorf("title=%q", got["TIT2"])
	}
	if got["TPE1"] != "薛之谦" {
		t.Errorf("artist=%q", got["TPE1"])
	}
	if got["TALB"] != "深深爱过你" {
		t.Errorf("album=%q", got["TALB"])
	}
	if got["TDRC"] != "2008" {
		t.Errorf("year=%q", got["TDRC"])
	}
	if got["TRCK"] != "3/9" {
		t.Errorf("track=%q", got["TRCK"])
	}
	if got["TPOS"] != "1/1" {
		t.Errorf("disc=%q", got["TPOS"])
	}
	if got["TCON"] != "Pop" {
		t.Errorf("genre=%q", got["TCON"])
	}
	if lyrics != "old lyrics" {
		t.Errorf("v2.2 ULT lyrics=%q", lyrics)
	}
	if !hasComm {
		t.Error("v2.2 COM frame not normalized to COMM")
	}
}

func TestParseID3v22PIC(t *testing.T) {
	img := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 40)...)
	img = append(img, 0xFF, 0xD9)
	// v2.2 PIC layout: encoding(1) + image size(3) + height(3) + depth(2) + width(3) + mime + NUL + data
	var pic []byte
	pic = append(pic, 0) // encoding
	pic = append(pic, byte(len(img)>>16), byte(len(img)>>8), byte(len(img)))
	pic = append(pic, 0, 0, 100) // height
	pic = append(pic, 0, 0)      // depth
	pic = append(pic, 0, 0, 200) // width
	pic = append(pic, []byte("image/jpeg")...)
	pic = append(pic, 0)
	pic = append(pic, img...)
	tag := buildID3v22Tag([]v22Frame{{id: "PIC", data: pic}})
	info := parseID3(tag)
	if len(info.Frames) != 1 || info.Frames[0].ID != "APIC" {
		t.Fatalf("frames=%+v", info.Frames)
	}
	gotImg, mime := parseAPIC(info.Frames[0])
	if mime != "image/jpeg" || !bytes.Equal(gotImg, img) {
		t.Errorf("cover mismatch: mime=%q len=%d", mime, len(gotImg))
	}
}

func TestParseID3v23Unchanged(t *testing.T) {
	info := parseID3(testMP3("晴天", "周杰伦", "叶惠美"))
	got := map[string]string{}
	for _, f := range info.Frames {
		got[f.ID] = textFrameValue(f)
	}
	if got["TIT2"] != "晴天" || got["TPE1"] != "周杰伦" || got["TALB"] != "叶惠美" {
		t.Errorf("v2.3 regression: %+v", got)
	}
}

func TestAIFFV22ReadAndRewrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "let you go.aif")
	orig := buildTestAIFF(buildID3v22Tag([]v22Frame{
		v22TextFrame("TT2", "Old Title"),
		v22TextFrame("TP1", "薛之谦"),
		v22TextFrame("TAL", "Old Album"),
		v22TextFrame("TYE", "2008"),
		v22TextFrame("TCO", "Pop"), // unmanaged frame, must survive rewrite
		{"ULT", append([]byte{0, 'e', 'n', 'g'}, []byte("old lyrics")...)},
		{"COM", append([]byte{0, 'e', 'n', 'g'}, []byte("iTunPGAP\x000")...)},
	}))
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	tag, _, err := readAIFF(p)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Title != "Old Title" || tag.Artist != "薛之谦" || tag.Album != "Old Album" || tag.Year != "2008" {
		t.Fatalf("readAIFF=%+v", tag)
	}
	if tag.Lyrics != "old lyrics" {
		t.Errorf("lyrics from v2.2 ULT=%q", tag.Lyrics)
	}
	if !tag.SupportedWrite {
		t.Errorf("AIFF with ID3 chunk should report SupportedWrite=true")
	}
	newTag := Tag{
		Title: "New Title", Artist: "新歌手", Album: "新专辑", Year: "2020",
		Track: "5", Disc: "1/2", Lyrics: "测试歌词",
		Cover: []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 0xFF, 0xD9}, CoverMime: "image/jpeg",
	}
	if err := writeAIFF(p, newTag); err != nil {
		t.Fatal(err)
	}
	got, _, err := readAIFF(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "New Title" || got.Artist != "新歌手" || got.Album != "新专辑" || got.Year != "2020" ||
		got.Track != "5" || got.Disc != "1/2" || got.Lyrics != "测试歌词" {
		t.Fatalf("after rewrite=%+v", got)
	}
	if !bytes.Equal(got.Cover, newTag.Cover) || got.CoverMime != "image/jpeg" {
		t.Errorf("cover mismatch after rewrite")
	}
	// Structural checks.
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	chunks := walkAIFF(t, after)
	id3Count := 0
	for _, c := range chunks {
		if c.id == "ID3 " || c.id == "id3 " {
			id3Count++
		}
	}
	if id3Count != 1 {
		t.Errorf("expected exactly 1 ID3 chunk, got %d", id3Count)
	}
	// Audio bytes preserved.
	origChunks := walkAIFF(t, orig)
	oldSSND, _ := chunkByid(origChunks, "SSND")
	newSSND, ok := chunkByid(chunks, "SSND")
	if !ok || !bytes.Equal(oldSSND, newSSND) {
		t.Errorf("SSND audio changed after rewrite")
	}
	// COMM preserved.
	oldCOMM, _ := chunkByid(origChunks, "COMM")
	newCOMM, ok := chunkByid(chunks, "COMM")
	if !ok || !bytes.Equal(oldCOMM, newCOMM) {
		t.Errorf("COMM chunk changed after rewrite")
	}
	// Unmanaged genre frame survives.
	id3Data, hasID3 := chunkByid(chunks, "ID3 ")
	if !hasID3 {
		t.Fatal("no ID3 chunk after rewrite")
	}
	info := parseID3(id3Data)
	genre := ""
	var hasComm bool
	for _, f := range info.Frames {
		switch f.ID {
		case "TCON":
			genre = textFrameValue(f)
		case "COMM":
			hasComm = true
		}
	}
	if genre != "Pop" {
		t.Errorf("unmanaged genre frame lost: %q", genre)
	}
	if !hasComm {
		t.Error("iTunes-style COM frame lost after rewrite")
	}
	// Rewrite again with different artist to verify idempotent replacement.
	newTag.Artist = "第二次歌手"
	if err := writeAIFF(p, newTag); err != nil {
		t.Fatal(err)
	}
	got2, _, _ := readAIFF(p)
	if got2.Artist != "第二次歌手" || got2.Title != "New Title" {
		t.Fatalf("second rewrite=%+v", got2)
	}
}

func TestAIFFWriteAppendsID3WhenMissing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "noTag.aif")
	orig := buildTestAIFF(nil)
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	tag, _, err := readAIFF(p)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Title != "" || !tag.SupportedWrite {
		t.Fatalf("initial tag=%+v", tag)
	}
	if err := writeAIFF(p, Tag{Title: "追加标题", Artist: "歌手B", Album: "专辑C", Cover: []byte{0x89, 'P', 'N', 'G', 1, 2}, CoverMime: "image/png"}); err != nil {
		t.Fatal(err)
	}
	got, _, err := readAIFF(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "追加标题" || got.Artist != "歌手B" || got.Album != "专辑C" {
		t.Fatalf("after append=%+v", got)
	}
	if !bytes.Equal(got.Cover, []byte{0x89, 'P', 'N', 'G', 1, 2}) {
		t.Errorf("cover lost after append")
	}
	after, _ := os.ReadFile(p)
	chunks := walkAIFF(t, after)
	oldChunks := walkAIFF(t, orig)
	oldSSND, _ := chunkByid(oldChunks, "SSND")
	newSSND, ok := chunkByid(chunks, "SSND")
	if !ok || !bytes.Equal(oldSSND, newSSND) {
		t.Errorf("audio changed after ID3 append")
	}
	// The appended ID3 chunk must come after the audio chunks.
	ssndIdx, id3Idx := -1, -1
	for i, c := range chunks {
		switch c.id {
		case "SSND":
			ssndIdx = i
		case "ID3 ":
			id3Idx = i
		}
	}
	if id3Idx <= ssndIdx {
		t.Errorf("ID3 chunk should be appended after audio chunks (ssnd=%d id3=%d)", ssndIdx, id3Idx)
	}
}

func TestAIFFWriteRejectsNonFORM(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "fake.aif")
	if err := os.WriteFile(p, []byte("not an AIFF file at all"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeAIFF(p, Tag{Title: "x"}); err == nil {
		t.Fatal("expected error writing tags to non-AIFF file")
	}
}

func TestAIFFWriteNoOpWhenEmpty(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "empty.aif")
	orig := buildTestAIFF(nil)
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeAIFF(p, Tag{}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(after, orig) {
		t.Errorf("empty-tag write should leave file untouched")
	}
}
