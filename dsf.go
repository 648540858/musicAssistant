package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Standard DSF files start with "DSD " header and store an optional ID3v2 tag
// at the offset given in header bytes 20..28. Some rippers use a nonstandard
// leading ID3v2 tag before the DSD chunk; dsfHeader then skips the prefix and
// reports dsfOff > 0 with the offset of the DSD header.
func dsfHeader(f *os.File, size int64) (ptr int64, dsfOff int64, ok bool, err error) {
	if size < 28 {
		return 0, 0, false, nil
	}
	var h [28]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return 0, 0, false, err
	}
	if string(h[:4]) == "DSD " {
		ptr = int64(binary.LittleEndian.Uint64(h[20:28]))
		return ptr, 0, true, nil
	}
	if string(h[:3]) == "ID3" && size >= 10+int64(syncsafe(h[6:10]))+28 {
		off := int64(10) + int64(syncsafe(h[6:10]))
		var d [28]byte
		if _, err := f.ReadAt(d[:], off); err != nil {
			return 0, 0, false, err
		}
		if string(d[:4]) != "DSD " {
			return 0, 0, false, nil
		}
		return 0, off, true, nil
	}
	return 0, 0, false, nil
}

// dsfStreamDuration computes the playback duration in seconds from the fmt
// chunk of a DSF file. All DSF chunk headers are little-endian; off should
// point at the first chunk after the DSD file header. Any leading ID3v2 tag
// is skipped (some rippers store it between the header and fmt). Duration =
// sampleCount / sampleRate, matching the DSF spec and mutagen.
func dsfStreamDuration(f *os.File, off, fileSize int64) float64 {
	for i := 0; i < 8; i++ {
		if off < 0 || off+12 > fileSize {
			return 0
		}
		hdr, err := readAtExact(f, off, 12)
		if err != nil || len(hdr) < 12 {
			return 0
		}
		switch string(hdr[:4]) {
		case "fmt ":
			if off+52 > fileSize {
				return 0
			}
			body, err := readAtExact(f, off, 52)
			if err != nil || len(body) < 52 {
				return 0
			}
			rate := uint64(binary.LittleEndian.Uint32(body[28:32]))
			samples := binary.LittleEndian.Uint64(body[36:44])
			if rate == 0 || samples == 0 {
				return 0
			}
			dur := float64(samples) / float64(rate)
			if dur <= 0 || dur > 7*24*3600 {
				return 0
			}
			return dur
		case "ID3":
			tsize := int64(syncsafe(hdr[6:10])) + 10
			if hdr[3] == 4 && hdr[5]&0x10 != 0 {
				tsize += 10
			}
			off += tsize
		case "DSD ":
			// File header chunk reached without fmt: no duration available.
			return 0
		default:
			// Skip unknown chunks using their (little-endian) size field.
			sz := int64(binary.LittleEndian.Uint64(hdr[4:12]))
			if sz < 8 || sz > 1<<30 {
				return 0
			}
			off += sz
		}
	}
	return 0
}

// dsfFileDuration opens a DSF file and returns its playback duration in
// seconds (0 when unknown).
func dsfFileDuration(p string) float64 {
	f, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	ptr, dsfOff, ok, err := dsfHeader(f, st.Size())
	if err != nil || !ok {
		return 0
	}
	// Nonstandard files (leading ID3v2 before the DSD chunk) report the
	// DSD header position in dsfOff and ptr == 0; start there in that case.
	start := ptr
	if start <= 0 {
		if dsfOff > 0 {
			start = dsfOff + 28 // skip the DSD file header to reach fmt/dsd chunks
		} else {
			start = 28
		}
	}
	return dsfStreamDuration(f, start, st.Size())
}

func tagFromID3Frames(info ID3Info) Tag {
	tag := Tag{SupportedWrite: true}
	for _, f := range info.Frames {
		switch f.ID {
		case "TIT2":
			tag.Title = textFrameValue(f)
		case "TPE1":
			tag.Artist = textFrameValue(f)
		case "TALB":
			tag.Album = textFrameValue(f)
		case "TDRC", "TYER":
			tag.Year = parseYear(textFrameValue(f))
		case "TRCK":
			tag.Track = textFrameValue(f)
		case "TPOS":
			tag.Disc = textFrameValue(f)
		case "USLT":
			u := parseUSLT(f)
			if tag.Lyrics == "" && u.Text != "" {
				tag.Lyrics = u.Text
			}
		case "APIC":
			if img, mime := parseAPIC(f); len(img) > 0 && len(tag.Cover) == 0 {
				tag.Cover = img
				tag.CoverMime = mime
				tag.CoverPresent = true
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
	return tag
}

func readDSFStandard(p string) (Tag, float64, error) {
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
	ptr, dsfOff, ok, err := dsfHeader(f, size)
	if err != nil {
		return Tag{}, 0, err
	}
	if !ok {
		return Tag{}, 0, fmt.Errorf("not a DSF file")
	}
	// Playback duration from the fmt chunk (0 when absent).
	start := ptr
	if start <= 0 {
		start = 28
	}
	dur := dsfStreamDuration(f, start, size)
	// ID3-prefixed layout keeps the tag at offset 0; standard layout uses ptr.
	tagPtr := ptr
	if dsfOff > 0 {
		tagPtr = 0
	}
	tag := Tag{SupportedWrite: true}
	if (tagPtr > 0 || dsfOff > 0) && tagPtr+10 <= size {
		var hdr [10]byte
		if _, err := f.ReadAt(hdr[:], tagPtr); err != nil {
			return Tag{}, 0, err
		}
		if string(hdr[:3]) == "ID3" {
			tsize := int(syncsafe(hdr[6:10]))
			total := 10 + tsize
			if int64(total) <= size-tagPtr {
				if total > 128*1024*1024 {
					total = 128 * 1024 * 1024
				}
				data := make([]byte, total)
				if _, err := f.ReadAt(data, tagPtr); err != nil && err != io.EOF {
					return Tag{}, 0, err
				}
				info := parseID3(data)
				base := tagFromID3Frames(info)
				tag = base
				tag.SupportedWrite = true
			}
		}
	}
	return tag, dur, nil
}

func readDSFStandardLite(p string) (Tag, float64, error) {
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
	ptr, dsfOff, ok, err := dsfHeader(f, size)
	if err != nil {
		return Tag{}, 0, err
	}
	if !ok {
		return Tag{}, 0, fmt.Errorf("not a DSF file")
	}
	// Playback duration from the fmt chunk (0 when absent).
	start := ptr
	if start <= 0 {
		start = 28
	}
	dur := dsfStreamDuration(f, start, size)
	// ID3-prefixed layout keeps the tag at offset 0; standard layout uses ptr.
	tagPtr := ptr
	if dsfOff > 0 {
		tagPtr = 0
	}
	tag := Tag{SupportedWrite: true}
	if (tagPtr <= 0 && dsfOff == 0) || tagPtr+10 > size {
		return tag, dur, nil
	}
	hdr, _ := readAtExact(f, tagPtr, 10)
	if len(hdr) < 10 || string(hdr[:3]) != "ID3" {
		return tag, dur, nil
	}
	major := hdr[3]
	flags := hdr[5]
	if flags&0x80 != 0 || flags&0x40 != 0 {
		return readDSFStandard(p)
	}
	tsize := int64(syncsafe(hdr[6:10]))
	bodyEnd := tagPtr + 10 + tsize
	if bodyEnd > size {
		bodyEnd = size
	}
	pos := tagPtr + 10
	for pos < bodyEnd {
		var id string
		var fsize int64
		var hlen int64
		if major == 2 {
			fh, _ := readAtExact(f, pos, 6)
			if len(fh) < 6 || fh[0] == 0 {
				break
			}
			id = string(fh[:3])
			fsize = int64(fh[3])<<16 | int64(fh[4])<<8 | int64(fh[5])
			hlen = 6
		} else {
			fh, _ := readAtExact(f, pos, 10)
			if len(fh) < 10 || fh[0] == 0 {
				break
			}
			id = string(fh[:4])
			if major == 4 {
				fsize = int64(syncsafe(fh[4:8]))
				if pos+10+fsize > bodyEnd {
					plain := int64(beUint32(fh[4:8]))
					if pos+10+plain <= bodyEnd {
						fsize = plain
					}
				}
			} else {
				fsize = int64(beUint32(fh[4:8]))
			}
			hlen = 10
		}
		if fsize < 0 || pos+hlen+fsize > bodyEnd {
			break
		}
		switch id {
		case "APIC", "PIC":
			tag.CoverPresent = true
		case "TIT2", "TPE1", "TALB", "TDRC", "TYER", "TRCK", "TPOS", "USLT", "TP1", "TAL", "TT2", "TYE", "TRK":
			if fsize <= 4*1024*1024 {
				data, _ := readAtExact(f, pos+hlen, int(fsize))
				fr := ID3Frame{ID: id, Data: data}
				switch id {
				case "TIT2", "TT2":
					tag.Title = textFrameValue(fr)
				case "TPE1", "TP1":
					tag.Artist = textFrameValue(fr)
				case "TALB", "TAL":
					tag.Album = textFrameValue(fr)
				case "TDRC", "TYER", "TYE":
					tag.Year = parseYear(textFrameValue(fr))
				case "TRCK", "TRK":
					tag.Track = textFrameValue(fr)
				case "TPOS":
					tag.Disc = textFrameValue(fr)
				case "USLT":
					u := parseUSLT(fr)
					if tag.Lyrics == "" && u.Text != "" {
						tag.Lyrics = u.Text
					}
				}
			}
		}
		pos += hlen + fsize
	}
	return tag, dur, nil
}

func buildFullID3TagFromTag(tags Tag) []byte {
	frames := []ID3Frame{}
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
		frames = append(frames, encodeID3APICFrame(tags.Cover, firstNonEmpty(tags.CoverMime, guessImageMime(tags.Cover))))
	}
	if len(frames) == 0 {
		return []byte{}
	}
	return buildID3(frames)
}

func writeDSFStandard(p string, tags Tag) error {
	orig, err := os.Open(p)
	if err != nil {
		return err
	}
	defer orig.Close()
	st, err := orig.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	if size < 28 {
		return fmt.Errorf("short DSF file")
	}
	_, dsfOff, ok, err := dsfHeader(orig, size)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("not a DSF file")
	}
	var newTag []byte
	if tags.Exact {
		newTag = buildFullID3TagFromTag(tags)
	} else {
		newTag = buildFullID3TagFromTag(tags)
	}
	if len(newTag) == 0 {
		// no metadata fields: we still append an empty ID3 tag so pointers remain valid
		frame := encodeID3TextFrame("TIT2", " ")
		newTag = buildID3([]ID3Frame{frame})
	}
	if dsfOff > 0 {
		// Nonstandard leading-ID3v2 layout: rewrite as new ID3 tag followed
		// by the original DSD stream.
		tmpf, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".ma.tmp.*")
		if err != nil {
			return err
		}
		tmp := tmpf.Name()
		okDone := false
		defer func() {
			if !okDone {
				tmpf.Close()
				os.Remove(tmp)
			}
		}()
		if _, err := tmpf.Write(newTag); err != nil {
			return err
		}
		if _, err := orig.Seek(dsfOff, io.SeekStart); err != nil {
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
		okDone = true
		return nil
	}
	hdr := make([]byte, 28)
	if _, err := orig.ReadAt(hdr, 0); err != nil {
		return err
	}
	if string(hdr[:4]) != "DSD " {
		return fmt.Errorf("not a DSF file")
	}
	ptr := int64(binary.LittleEndian.Uint64(hdr[20:28]))
	oldTagEnd := int64(0)
	if ptr > 0 && ptr+10 <= size {
		th, _ := readAtExact(orig, ptr, 10)
		if len(th) >= 10 && string(th[:3]) == "ID3" {
			tsize := int64(syncsafe(th[6:10]))
			oldTagEnd = ptr + 10 + tsize
			if th[3] == 4 && th[5]&0x10 != 0 {
				oldTagEnd += 10
			}
			if oldTagEnd > size {
				oldTagEnd = size
			}
		}
	}
	appendMode := ptr == 0 || ptr < 28 || oldTagEnd == 0
	if appendMode {
		ptr = size
		oldTagEnd = size
	}
	newSize := size + int64(len(newTag))
	if oldTagEnd > ptr {
		newSize = size - (oldTagEnd - ptr) + int64(len(newTag))
	}
	binary.LittleEndian.PutUint64(hdr[12:20], uint64(newSize))
	binary.LittleEndian.PutUint64(hdr[20:28], uint64(ptr))

	tmpf, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".ma.tmp.*")
	if err != nil {
		return err
	}
	tmp := tmpf.Name()
	okDone := false
	defer func() {
		if !okDone {
			tmpf.Close()
			os.Remove(tmp)
		}
	}()
	// Write prefix up to tag pointer (or entire original file if appending).
	if _, err := tmpf.Write(hdr); err != nil {
		return err
	}
	writeUntil := ptr
	if appendMode {
		writeUntil = size
	}
	if writeUntil > 28 {
		if _, err := orig.Seek(28, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.CopyN(tmpf, orig, writeUntil-28); err != nil {
			return err
		}
	}
	if _, err := tmpf.Write(newTag); err != nil {
		return err
	}
	if !appendMode && oldTagEnd < size {
		if _, err := orig.Seek(oldTagEnd, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.Copy(tmpf, orig); err != nil {
			return err
		}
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
	okDone = true
	return nil
}

var _ = strings.TrimSpace
