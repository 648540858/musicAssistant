package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"
)

var _ = gif.Decode
var _ = png.Decode

const wmaMaxDescriptorValue = 65535

func resizeImageNearest(src image.Image, w, h int) *image.RGBA {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, color.White)
		}
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return dst
	}
	for y := 0; y < h; y++ {
		sy := sb.Min.Y + y*sh/h
		for x := 0; x < w; x++ {
			sx := sb.Min.X + x*sw/w
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func shrinkCoverForWMA(img []byte, mime string) []byte {
	if len(img) <= wmaMaxDescriptorValue-12 {
		return img
	}
	decoded, _, err := image.Decode(bytes.NewReader(img))
	if err == nil {
		b := decoded.Bounds()
		maxSide := b.Dx()
		if b.Dy() > maxSide {
			maxSide = b.Dy()
		}
		if maxSide > 1000 {
			maxSide = 1000
		}
		for attempts := 0; attempts < 14 && maxSide >= 80; attempts++ {
			w := b.Dx() * maxSide / maxInt(b.Dx(), b.Dy())
			h := b.Dy() * maxSide / maxInt(b.Dx(), b.Dy())
			if w < 1 {
				w = 1
			}
			if h < 1 {
				h = 1
			}
			resized := resizeImageNearest(decoded, w, h)
			for _, q := range []int{82, 70, 58, 45} {
				var out bytes.Buffer
				if encErr := jpeg.Encode(&out, resized, &jpeg.Options{Quality: q}); encErr == nil {
					if out.Len() <= wmaMaxDescriptorValue-24 {
						return out.Bytes()
					}
				}
			}
			maxSide = maxSide * 4 / 5
		}
	}
	if ff := resolveFFmpeg(""); ff != "" {
		in, e1 := os.CreateTemp("", "ma-wma-cover-*")
		if e1 == nil {
			inName := in.Name()
			_, _ = in.Write(img)
			_ = in.Close()
			defer os.Remove(inName)
			for _, side := range []int{800, 600, 420, 300, 200} {
				out, e2 := os.CreateTemp("", "ma-wma-cover-out-*.jpg")
				if e2 != nil {
					continue
				}
				outName := out.Name()
				_ = out.Close()
				args := []string{"-v", "error", "-i", inName, "-vf", fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", side, side), "-frames:v", "1", "-q:v", "5", "-y", outName}
				if exec.Command(ff, args...).Run() == nil {
					if b, rerr := os.ReadFile(outName); rerr == nil && len(b) > 0 && len(b) <= wmaMaxDescriptorValue-24 {
						_ = os.Remove(outName)
						return b
					}
				}
				_ = os.Remove(outName)
			}
		}
	}
	// Last resort: truncate is worse than failing; return original and let writer report.
	return img
}

func hasLeadingID3(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [3]byte
	_, err = io.ReadFull(f, b[:])
	return err == nil && string(b[:]) == "ID3"
}

// ---- AIFF support (ID3 chunk read/write) ----

func readAIFF(p string) (Tag, float64, error) {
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
	if size < 12 {
		return Tag{}, 0, errors.New("short AIFF")
	}
	var h [12]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return Tag{}, 0, err
	}
	if string(h[:4]) != "FORM" {
		return Tag{}, 0, errors.New("not an AIFF file")
	}
	pos := int64(12)
	for i := 0; i < 2000 && pos+8 <= size; i++ {
		var ch [8]byte
		if _, err := f.ReadAt(ch[:], pos); err != nil {
			break
		}
		cid := string(ch[:4])
		csz := int64(binary.BigEndian.Uint32(ch[4:8]))
		if csz < 0 || pos+8+csz > size {
			break
		}
		if cid == "ID3 " || cid == "id3 " {
			if csz > 256*1024*1024 {
				return Tag{}, 0, errors.New("AIFF ID3 chunk too large")
			}
			data := make([]byte, csz)
			if _, err := f.ReadAt(data, pos+8); err != nil {
				return Tag{}, 0, err
			}
			return tagFromID3Bytes(data), 0, nil
		}
		pos += 8 + csz + (csz & 1)
	}
	// No ID3 chunk: tags can still be written by appending one.
	return Tag{SupportedWrite: true}, 0, nil
}

func tagFromID3Bytes(data []byte) Tag {
	info := parseID3(data)
	t := Tag{}
	for _, f := range info.Frames {
		switch f.ID {
		case "TIT2":
			t.Title = textFrameValue(f)
		case "TPE1":
			t.Artist = textFrameValue(f)
		case "TALB":
			t.Album = textFrameValue(f)
		case "TDRC", "TYER":
			t.Year = parseYear(textFrameValue(f))
		case "TRCK":
			t.Track = textFrameValue(f)
		case "TPOS":
			t.Disc = textFrameValue(f)
		case "USLT":
			u := parseUSLT(f)
			if t.Lyrics == "" && u.Text != "" {
				t.Lyrics = u.Text
			}
		case "APIC":
			if img, mime := parseAPIC(f); len(img) > 0 && len(t.Cover) == 0 {
				t.Cover = img
				t.CoverMime = mime
			}
		}
	}
	if t.Title == "" {
		t.Title = info.V1Title
	}
	if t.Artist == "" {
		t.Artist = info.V1Artist
	}
	if t.Album == "" {
		t.Album = info.V1Album
	}
	if t.Year == "" {
		t.Year = info.V1Year
	}
	t.SupportedWrite = true
	return t
}

// writeAIFF rewrites the ID3 chunk of an AIFF file in place, or appends a new
// one at the end of the FORM when the file has no ID3 chunk yet. All other
// chunks are copied verbatim (including their padding bytes).
func writeAIFF(p string, tags Tag) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if len(data) < 12 || string(data[0:4]) != "FORM" {
		return errors.New("not an AIFF file")
	}
	formEnd := int64(8) + int64(beUint32(data[4:8]))
	if formEnd > int64(len(data)) {
		formEnd = int64(len(data))
	}
	type aiffChunk struct {
		start int
		size  int
		id    string
	}
	var chunks []aiffChunk
	id3First := -1
	pos := int64(12)
	for pos+8 <= formEnd {
		id := string(data[pos : pos+4])
		csz := int64(beUint32(data[pos+4 : pos+8]))
		if csz < 0 || pos+8+csz > int64(len(data)) {
			break
		}
		chunks = append(chunks, aiffChunk{start: int(pos), size: int(csz), id: id})
		if (id == "ID3 " || id == "id3 ") && id3First < 0 {
			id3First = len(chunks) - 1
		}
		pos += 8 + csz + (csz & 1)
	}
	var oldFrames []ID3Frame
	if id3First >= 0 {
		c := chunks[id3First]
		if c.size > 0 && c.start+8+c.size <= len(data) {
			oldFrames = parseID3(data[c.start+8 : c.start+8+c.size]).Frames
		}
	}
	id3 := buildID3(planID3Frames(oldFrames, tags))
	if len(id3) == 0 && id3First < 0 {
		return nil
	}
	var typeB []byte
	if len(data) >= 12 {
		typeB = append([]byte(nil), data[8:12]...)
	} else {
		typeB = []byte("AIFF")
	}
	// FORM size covers everything after the 8-byte header: form type + chunks.
	var bodyLen int64 = int64(len(typeB))
	for _, c := range chunks {
		if c.id == "ID3 " || c.id == "id3 " {
			continue
		}
		bodyLen += int64(8 + c.size + (c.size & 1))
	}
	if len(id3) > 0 {
		bodyLen += int64(8 + len(id3) + (len(id3) & 1))
	}
	var out bytes.Buffer
	out.Write([]byte("FORM"))
	out.Write(beU32(uint32(bodyLen)))
	out.Write(typeB)
	wroteID3 := false
	for i, c := range chunks {
		if c.id == "ID3 " || c.id == "id3 " {
			// Replace the first ID3 chunk in place; drop any extra ones.
			if !wroteID3 && i == id3First && len(id3) > 0 {
				writeAIFFID3Chunk(&out, id3)
				wroteID3 = true
			}
			continue
		}
		out.Write(data[c.start : c.start+8+c.size])
		if c.size&1 == 1 {
			out.WriteByte(0) // chunks must be even-sized per the AIFF spec
		}
	}
	if !wroteID3 && len(id3) > 0 {
		writeAIFFID3Chunk(&out, id3)
	}
	// Keep any trailing bytes beyond the declared FORM size.
	if int64(len(data)) > formEnd {
		out.Write(data[formEnd:])
	}
	return writeTempRename(p, out.Bytes())
}

func writeAIFFID3Chunk(out *bytes.Buffer, id3 []byte) {
	out.WriteString("ID3 ")
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(len(id3)))
	out.Write(sz[:])
	out.Write(id3)
	if len(id3)&1 == 1 {
		out.WriteByte(0)
	}
}

// ---- WMA / ASF support (basic fields + WM/Picture cover) ----

var (
	asfHeaderGUID      = []byte{0x30, 0x26, 0xb2, 0x75, 0x8e, 0x66, 0xcf, 0x11, 0xa6, 0xd9, 0x00, 0xaa, 0x00, 0x62, 0xce, 0x6c}
	asfFilePropsGUID   = []byte{0xa1, 0xdc, 0xab, 0x8c, 0x47, 0xa9, 0xcf, 0x11, 0x8e, 0xe4, 0x00, 0xc0, 0x0c, 0x20, 0x53, 0x65}
	asfContentDescGUID = []byte{0x33, 0x26, 0xb2, 0x75, 0x8e, 0x66, 0xcf, 0x11, 0xa6, 0xd9, 0x00, 0xaa, 0x00, 0x62, 0xce, 0x6c}
	asfExtDescGUID     = []byte{0x40, 0xa4, 0xd0, 0xd2, 0x07, 0xe3, 0xd2, 0x11, 0x97, 0xf0, 0x00, 0xa0, 0xc9, 0x5e, 0xa8, 0x50}
)

type asfSubObject struct {
	GUID []byte
	Raw  []byte
	Data []byte
}

type asfDescriptor struct {
	Name     string
	ValueTyp uint16
	Value    []byte
}

func parseASFHeaderObjects(hdr []byte) ([]asfSubObject, []byte, error) {
	if len(hdr) < 30 || !bytes.Equal(hdr[:16], asfHeaderGUID) {
		return nil, nil, errors.New("not an ASF header")
	}
	hsize := int(binary.LittleEndian.Uint64(hdr[16:24]))
	if hsize < 30 || hsize > len(hdr) {
		return nil, nil, fmt.Errorf("invalid ASF header size %d", hsize)
	}
	objs := []asfSubObject{}
	pos := 30
	for pos+24 <= hsize {
		guid := append([]byte(nil), hdr[pos:pos+16]...)
		osz := int(binary.LittleEndian.Uint64(hdr[pos+16 : pos+24]))
		if osz < 24 || pos+osz > hsize {
			return nil, nil, errors.New("invalid ASF subobject size")
		}
		raw := append([]byte(nil), hdr[pos:pos+osz]...)
		objs = append(objs, asfSubObject{GUID: guid, Raw: raw, Data: raw[24:]})
		pos += osz
	}
	var tail []byte
	if pos < hsize {
		tail = append([]byte(nil), hdr[pos:hsize]...)
	}
	return objs, tail, nil
}

func trimUTF16String(b []byte) string {
	if len(b)%2 == 1 {
		b = b[:len(b)-1]
	}
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		v := binary.LittleEndian.Uint16(b[i : i+2])
		if v == 0 {
			break
		}
		u = append(u, v)
	}
	return strings.TrimSpace(string(utf16.Decode(u)))
}

func encodeUTF16LEZ(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u)*2+2)
	for _, v := range u {
		out = append(out, byte(v), byte(v>>8))
	}
	return append(out, 0, 0)
}

func parseContentDescription(data []byte) (fields [5][]byte, err error) {
	if len(data) < 10 {
		return fields, errors.New("short content description")
	}
	lens := make([]int, 5)
	total := 10
	for i := 0; i < 5; i++ {
		lens[i] = int(binary.LittleEndian.Uint16(data[i*2 : i*2+2]))
		total += lens[i]
	}
	if total > len(data) {
		return fields, errors.New("truncated content description")
	}
	off := 10
	for i := 0; i < 5; i++ {
		fields[i] = append([]byte(nil), data[off:off+lens[i]]...)
		off += lens[i]
	}
	return fields, nil
}

func buildContentDescObject(fields [5][]byte, title, author string) []byte {
	titleB := []byte(nil)
	authorB := encodeUTF16LEZ(author)
	if strings.TrimSpace(title) != "" {
		titleB = encodeUTF16LEZ(title)
	}
	copyright, desc, rating := fields[2], fields[3], fields[4]
	if authorB == nil {
		authorB = []byte{0, 0}
	}
	arr := [5][]byte{titleB, authorB, copyright, desc, rating}
	payload := make([]byte, 0, 10+len(titleB)+len(authorB)+len(copyright)+len(desc)+len(rating))
	for _, v := range arr {
		if len(v) > 65535 {
			v = v[:65535]
		}
		tmp := make([]byte, 2)
		binary.LittleEndian.PutUint16(tmp, uint16(len(v)))
		payload = append(payload, tmp...)
	}
	for _, v := range arr {
		if len(v) > 65535 {
			v = v[:65535]
		}
		payload = append(payload, v...)
	}
	obj := make([]byte, 24, 24+len(payload))
	copy(obj, asfContentDescGUID)
	binary.LittleEndian.PutUint64(obj[16:24], uint64(24+len(payload)))
	return append(obj, payload...)
}

func parseExtDescriptors(data []byte) ([]asfDescriptor, error) {
	if len(data) < 2 {
		return nil, nil
	}
	count := int(binary.LittleEndian.Uint16(data[:2]))
	pos := 2
	out := []asfDescriptor{}
	for i := 0; i < count; i++ {
		if pos+2 > len(data) {
			break
		}
		nameLen := int(binary.LittleEndian.Uint16(data[pos : pos+2]))
		pos += 2
		if pos+nameLen+4 > len(data) {
			break
		}
		name := trimUTF16String(data[pos : pos+nameLen])
		pos += nameLen
		vtyp := binary.LittleEndian.Uint16(data[pos : pos+2])
		vlen := int(binary.LittleEndian.Uint16(data[pos+2 : pos+4]))
		pos += 4
		if pos+vlen > len(data) {
			break
		}
		val := append([]byte(nil), data[pos:pos+vlen]...)
		pos += vlen
		out = append(out, asfDescriptor{Name: name, ValueTyp: vtyp, Value: val})
	}
	return out, nil
}

func buildExtDescObject(descs []asfDescriptor) []byte {
	var payload bytes.Buffer
	tmp := make([]byte, 2)
	binary.LittleEndian.PutUint16(tmp, uint16(len(descs)))
	payload.Write(tmp)
	for _, d := range descs {
		nameB := encodeUTF16LEZ(d.Name)
		binary.LittleEndian.PutUint16(tmp, uint16(len(nameB)))
		payload.Write(tmp)
		payload.Write(nameB)
		binary.LittleEndian.PutUint16(tmp, d.ValueTyp)
		payload.Write(tmp)
		binary.LittleEndian.PutUint16(tmp, uint16(len(d.Value)))
		payload.Write(tmp)
		payload.Write(d.Value)
	}
	obj := make([]byte, 24, 24+payload.Len())
	copy(obj, asfExtDescGUID)
	binary.LittleEndian.PutUint64(obj[16:24], uint64(24+payload.Len()))
	return append(obj, payload.Bytes()...)
}

func parseWMFPicture(v []byte) ([]byte, string) {
	if len(v) < 5 {
		return nil, ""
	}
	// picture type (1 byte), data length (4 bytes LE)
	dataLen := int(binary.LittleEndian.Uint32(v[1:5]))
	pos := 5
	// MIME is UTF-16LE until double NUL
	mimeEnd := -1
	for i := pos; i+1 < len(v); i += 2 {
		if v[i] == 0 && v[i+1] == 0 {
			mimeEnd = i
			break
		}
	}
	if mimeEnd < 0 {
		return nil, ""
	}
	mime := trimUTF16String(v[pos:mimeEnd])
	pos = mimeEnd + 2
	// description until double NUL
	descEnd := -1
	for i := pos; i+1 < len(v); i += 2 {
		if v[i] == 0 && v[i+1] == 0 {
			descEnd = i
			break
		}
	}
	if descEnd < 0 {
		return nil, ""
	}
	pos = descEnd + 2
	if pos+dataLen > len(v) {
		dataLen = len(v) - pos
	}
	if dataLen <= 0 {
		return nil, ""
	}
	return append([]byte(nil), v[pos:pos+dataLen]...), mime
}

func buildWMFPicture(img []byte, mime string) []byte {
	if mime == "" {
		mime = guessImageMime(img)
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	var b bytes.Buffer
	b.WriteByte(3) // front cover
	tmp4 := make([]byte, 4)
	binary.LittleEndian.PutUint32(tmp4, uint32(len(img)))
	b.Write(tmp4)
	b.Write(encodeUTF16LEZ(mime))
	b.Write([]byte{0, 0})
	b.Write(img)
	return b.Bytes()
}

func readWMA(p string) (Tag, float64, error) {
	f, err := os.Open(p)
	if err != nil {
		return Tag{}, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Tag{}, 0, err
	}
	if st.Size() < 30 {
		return Tag{}, 0, errors.New("short ASF file")
	}
	var hbuf [30]byte
	if _, err := f.ReadAt(hbuf[:], 0); err != nil {
		return Tag{}, 0, err
	}
	if !bytes.Equal(hbuf[:16], asfHeaderGUID) {
		return Tag{}, 0, errors.New("not a WMA/ASF file")
	}
	hsize := int(binary.LittleEndian.Uint64(hbuf[16:24]))
	if hsize < 30 || int64(hsize) > st.Size() || hsize > 512*1024*1024 {
		return Tag{}, 0, errors.New("invalid ASF header size")
	}
	hdr := make([]byte, hsize)
	copy(hdr, hbuf[:])
	if _, err := f.ReadAt(hdr[30:], 30); err != nil && err != io.EOF {
		return Tag{}, 0, err
	}
	objs, _, err := parseASFHeaderObjects(hdr)
	if err != nil {
		return Tag{}, 0, err
	}
	tag := Tag{SupportedWrite: true}
	dur := 0.0
	for _, o := range objs {
		switch {
		case bytes.Equal(o.GUID, asfFilePropsGUID) && len(o.Data) >= 48:
			// Play Duration is at payload offset 40, in 100ns units.
			pd := binary.LittleEndian.Uint64(o.Data[40:48])
			dur = float64(pd) / 1e7
		case bytes.Equal(o.GUID, asfContentDescGUID):
			fields, err := parseContentDescription(o.Data)
			if err == nil {
				tag.Title = trimUTF16String(fields[0])
				tag.Artist = trimUTF16String(fields[1])
			}
		case bytes.Equal(o.GUID, asfExtDescGUID):
			descs, _ := parseExtDescriptors(o.Data)
			for _, d := range descs {
				switch strings.ToLower(d.Name) {
				case "wm/albumtitle":
					tag.Album = trimUTF16String(d.Value)
				case "wm/year":
					tag.Year = parseYear(trimUTF16String(d.Value))
				case "wm/tracknumber", "wm/track":
					if tag.Track == "" {
						tag.Track = trimUTF16String(d.Value)
					}
				case "wm/lyrics":
					tag.Lyrics = trimUTF16String(d.Value)
				case "wm/picture":
					if len(tag.Cover) == 0 {
						if img, mime := parseWMFPicture(d.Value); len(img) > 0 {
							tag.Cover = img
							tag.CoverMime = mime
						}
					}
				}
			}
		}
	}
	tag.Artist = normalizeArtist(tag.Artist)
	return tag, dur, nil
}

func writeWMA(p string, tags Tag) error {
	orig, err := os.Open(p)
	if err != nil {
		return err
	}
	defer orig.Close()
	st, err := orig.Stat()
	if err != nil {
		return err
	}
	if st.Size() < 30 {
		return errors.New("short ASF file")
	}
	var hbuf [30]byte
	if _, err := io.ReadFull(orig, hbuf[:]); err != nil {
		return err
	}
	if !bytes.Equal(hbuf[:16], asfHeaderGUID) {
		return errors.New("not a WMA/ASF file")
	}
	hsize := int64(binary.LittleEndian.Uint64(hbuf[16:24]))
	if hsize < 30 || hsize > st.Size() || hsize > 512*1024*1024 {
		return errors.New("invalid ASF header size")
	}
	hdr := make([]byte, hsize)
	copy(hdr, hbuf[:])
	if _, err := io.ReadFull(orig, hdr[30:]); err != nil {
		return err
	}
	objs, tail, err := parseASFHeaderObjects(hdr)
	if err != nil {
		return err
	}
	var oldContentFields [5][]byte
	descs := []asfDescriptor{}
	hasContent, hasExt := false, false
	for _, o := range objs {
		if bytes.Equal(o.GUID, asfContentDescGUID) {
			hasContent = true
			if f, err := parseContentDescription(o.Data); err == nil {
				oldContentFields = f
			}
		}
		if bytes.Equal(o.GUID, asfExtDescGUID) {
			hasExt = true
			if ds, err := parseExtDescriptors(o.Data); err == nil {
				descs = ds
			}
		}
	}
	_ = hasContent
	_ = hasExt
	// Update extended descriptors.
	setDesc := func(name string, typ uint16, value []byte, present bool) {
		for i := range descs {
			if strings.EqualFold(descs[i].Name, name) {
				if !present {
					descs = append(descs[:i], descs[i+1:]...)
					return
				}
				descs[i].ValueTyp = typ
				descs[i].Value = value
				return
			}
		}
		if present {
			descs = append(descs, asfDescriptor{Name: name, ValueTyp: typ, Value: value})
		}
	}
	setText := func(name, value string) {
		v := strings.TrimSpace(value)
		if v == "" {
			setDesc(name, 0, nil, false)
			return
		}
		setDesc(name, 0, encodeUTF16LEZ(v), true)
	}
	setText("WM/AlbumTitle", tags.Album)
	setText("WM/Year", parseYear(tags.Year))
	setText("WM/TrackNumber", tags.Track)
	setText("WM/Lyrics", tags.Lyrics)
	if len(tags.Cover) > 0 {
		cover := tags.Cover
		coverMime := tags.CoverMime
		pic := buildWMFPicture(cover, coverMime)
		if len(pic) > wmaMaxDescriptorValue {
			shrunk := shrinkCoverForWMA(cover, coverMime)
			pic = buildWMFPicture(shrunk, "image/jpeg")
		}
		if len(pic) > wmaMaxDescriptorValue {
			return errors.New("封面过大，无法写入 WMA（压缩后仍超过 64KB）")
		}
		setDesc("WM/Picture", 1, pic, true)
	} else {
		setDesc("WM/Picture", 1, nil, false)
	}
	for i := range descs {
		v := descs[i].Value
		if len(v) > wmaMaxDescriptorValue {
			if descs[i].ValueTyp == 0 {
				limit := wmaMaxDescriptorValue - 2
				limit -= limit % 2
				descs[i].Value = append([]byte(nil), v[:limit]...)
			} else {
				return fmt.Errorf("WMA 字段 %s 数据过大", descs[i].Name)
			}
		}
	}
	sort.SliceStable(descs, func(i, j int) bool { return descs[i].Name < descs[j].Name })
	contentObj := buildContentDescObject(oldContentFields, tags.Title, tags.Artist)
	var extObj []byte
	if len(descs) > 0 {
		extObj = buildExtDescObject(descs)
	}
	newObjs := [][]byte{}
	contentInserted, extInserted := false, false
	for _, o := range objs {
		if bytes.Equal(o.GUID, asfContentDescGUID) {
			if !contentInserted {
				newObjs = append(newObjs, contentObj)
				contentInserted = true
			}
			continue
		}
		if bytes.Equal(o.GUID, asfExtDescGUID) {
			if !extInserted && len(extObj) > 0 {
				newObjs = append(newObjs, extObj)
				extInserted = true
			}
			continue
		}
		newObjs = append(newObjs, o.Raw)
	}
	if !contentInserted {
		newObjs = append(newObjs, contentObj)
	}
	if !extInserted && len(extObj) > 0 {
		newObjs = append(newObjs, extObj)
	}
	newSize := 30 + len(tail)
	for _, o := range newObjs {
		newSize += len(o)
	}
	var nh bytes.Buffer
	nh.Write(hbuf[:16])
	sz := make([]byte, 8)
	binary.LittleEndian.PutUint64(sz, uint64(newSize))
	nh.Write(sz)
	cnt := make([]byte, 4)
	binary.LittleEndian.PutUint32(cnt, uint32(len(newObjs)))
	nh.Write(cnt)
	nh.Write(hbuf[28:30])
	for _, o := range newObjs {
		nh.Write(o)
	}
	nh.Write(tail)

	tmpf, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".ma.tmp.*")
	if err != nil {
		return err
	}
	tmp := tmpf.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmpf.Close()
			os.Remove(tmp)
		}
	}()
	if _, err := tmpf.Write(nh.Bytes()); err != nil {
		return err
	}
	if _, err := orig.Seek(hsize, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(tmpf, orig); err != nil {
		return err
	}
	if err := tmpf.Sync(); err != nil {
		return err
	}
	if err := tmpf.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmp, st.Mode().Perm())
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	cleanup = false
	return nil
}
