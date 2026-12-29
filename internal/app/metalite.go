package app

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
)

// Lite readers used during library scanning: they read only text metadata and
// skip embedded cover payloads, keeping scans fast even with large artwork.

func safeReadSongFileLite(p string) (tag Tag, dur float64, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("读取标签异常: %v", rec)
		}
	}()
	return readSongFileLite(p)
}

func readSongFileLite(p string) (Tag, float64, error) {
	f := contentFormat(p)
	switch f {
	case "mp3":
		return readMP3Lite(p)
	case "dsf":
		if hasLeadingID3(p) {
			tag, _, err := readMP3Lite(p)
			return tag, dsfFileDuration(p), err
		}
		return readDSFStandardLite(p)
	case "dff":
		if hasLeadingID3(p) {
			tag, _, err := readMP3Lite(p)
			return tag, dffFileDuration(p), err
		}
		return Tag{SupportedWrite: false}, dffFileDuration(p), nil
	case "ape":
		if hasLeadingID3(p) {
			return readMP3Lite(p)
		}
		return Tag{SupportedWrite: false}, 0, nil
	case "flac":
		return readFLACLite(p)
	case "wma":
		return readWMA(p)
	case "aiff":
		return readAIFF(p)
	case "m4a":
		return readM4A(p)
	case "ogg":
		return readOGG(p)
	}
	return Tag{}, 0, nil
}

func readAtExact(f *os.File, off int64, n int) ([]byte, error) {
	if n < 0 {
		return nil, io.ErrUnexpectedEOF
	}
	buf := make([]byte, n)
	if n == 0 {
		return buf, nil
	}
	_, err := f.ReadAt(buf, off)
	if err == io.EOF && len(buf) > 0 {
		return buf, nil
	}
	return buf, err
}

func readMP3Lite(p string) (Tag, float64, error) {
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
	hdr, err := readAtExact(f, 0, 10)
	if err != nil {
		return Tag{}, 0, err
	}
	tag := Tag{}
	audioStart := int64(0)
	if len(hdr) >= 10 && string(hdr[:3]) == "ID3" && hdr[3] != 0xFF {
		major := hdr[3]
		flags := hdr[5]
		if flags&0x80 != 0 || flags&0x40 != 0 {
			// Unusual unsynchronised/extended tag: fall back to full reader.
			return readMP3(p)
		}
		tagSize := int64(syncsafe(hdr[6:10]))
		bodyEnd := 10 + tagSize
		if bodyEnd > size {
			bodyEnd = size
		}
		audioStart = bodyEnd
		pos := int64(10)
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
			dataOff := pos + hlen
			switch id {
			case "APIC", "PIC":
				tag.CoverPresent = true
			case "TIT2", "TPE1", "TALB", "TDRC", "TYER", "TRCK", "TPOS", "USLT", "TP1", "TAL", "TT2", "TYE", "TRK":
				if fsize <= 4*1024*1024 {
					data, _ := readAtExact(f, dataOff, int(fsize))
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
			pos = dataOff + fsize
		}
	} else {
		audioStart = 0
	}
	// ID3v1 fallback
	hasV1 := false
	if size >= 128 {
		if tail, err := readAtExact(f, size-128, 128); err == nil && len(tail) == 128 && string(tail[:3]) == "TAG" {
			hasV1 = true
			if tag.Title == "" {
				tag.Title = trimTagString(string(tail[3:33]))
			}
			if tag.Artist == "" {
				tag.Artist = trimTagString(string(tail[33:63]))
			}
			if tag.Album == "" {
				tag.Album = trimTagString(string(tail[63:93]))
			}
			if tag.Year == "" {
				tag.Year = trimTagString(string(tail[93:97]))
			}
		}
	}
	// Fast duration estimate from first MPEG frame header and file size.
	dur := 0.0
	if probe, _ := readAtExact(f, audioStart, 16*1024); len(probe) > 16 {
		idx := -1
		if i := bytesIndexOfBytes(probe, []byte{0xFF, 0xFB}); i >= 0 {
			idx = i
		} else if i := bytesIndexOfBytes(probe, []byte{0xFF, 0xF7}); i >= 0 {
			idx = i
		}
		if idx >= 0 && idx+3 < len(probe) {
			if kbps := mp3FrameBitrateKbps(probe[idx+1], probe[idx+2]); kbps > 0 && size > audioStart {
				audioBytes := size - audioStart
				if hasV1 && audioBytes > 128 {
					audioBytes -= 128
				}
				dur = float64(audioBytes) / float64(kbps*1000/8)
			}
		}
	}
	tag.SupportedWrite = true
	return tag, dur, nil
}

func flacStreamInfoDuration(payload []byte) float64 {
	if len(payload) < 18 {
		return 0
	}
	x := binary.BigEndian.Uint64(payload[10:18])
	sampleRate := (x >> 44) & 0xFFFFF
	totalSamples := x & 0xFFFFFFFFF
	if sampleRate == 0 || totalSamples == 0 {
		return 0
	}
	return float64(totalSamples) / float64(sampleRate)
}

func readFLACLite(p string) (Tag, float64, error) {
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
	base := int64(0)
	if id3hdr, _ := readAtExact(f, 0, 10); len(id3hdr) >= 10 {
		if l := leadingID3TagLen(id3hdr); l > 0 {
			base = int64(l)
		}
	}
	sig, _ := readAtExact(f, base, 4)
	if string(sig) != "fLaC" {
		return Tag{}, 0, nil
	}
	tag := Tag{SupportedWrite: true}
	dur := 0.0
	off := base + 4
	for i := 0; i < 10000 && off+4 <= size; i++ {
		hbuf, _ := readAtExact(f, off, 4)
		if len(hbuf) < 4 {
			break
		}
		hdr := beUint32(hbuf)
		typ := int((hdr >> 24) & 0x7F)
		last := hdr&0x80000000 != 0
		blen := int64(hdr & 0xFFFFFF)
		off += 4
		if blen < 0 || off+blen > size {
			break
		}
		if typ == 0 && blen >= 18 {
			sb, _ := readAtExact(f, off, 18)
			if d := flacStreamInfoDuration(sb); d > 0 {
				dur = d
			}
		} else if typ == 6 {
			tag.CoverPresent = true
		} else if typ == 4 {
			// Streaming Vorbis comment parse; skip picture payloads.
			pos := off
			vlenB, _ := readAtExact(f, pos, 4)
			if len(vlenB) == 4 {
				vlen := int64(leUint32(vlenB))
				pos += 4 + vlen
				if pos+4 <= off+blen {
					cntB, _ := readAtExact(f, pos, 4)
					count := int(leUint32(cntB))
					pos += 4
					for j := 0; j < count && pos+4 <= off+blen; j++ {
						lenB, _ := readAtExact(f, pos, 4)
						if len(lenB) < 4 {
							break
						}
						l := int64(leUint32(lenB))
						pos += 4
						if l < 0 || pos+l > off+blen {
							break
						}
						prefLen := int(l)
						if prefLen > 64 {
							prefLen = 64
						}
						pref, _ := readAtExact(f, pos, prefLen)
						eq := -1
						for k, c := range pref {
							if c == '=' {
								eq = k
								break
							}
						}
						key := ""
						if eq > 0 {
							key = strings.ToUpper(string(pref[:eq]))
						}
						if key == "METADATA_BLOCK_PICTURE" || key == "COVERART" {
							tag.CoverPresent = true
						} else if eq > 0 && l <= 4*1024*1024 {
							val, _ := readAtExact(f, pos, int(l))
							line := string(val)
							if e := strings.Index(line, "="); e >= 0 {
								valStr := strings.TrimSpace(line[e+1:])
								switch key {
								case "TITLE":
									tag.Title = valStr
								case "ARTIST":
									tag.Artist = firstNonEmpty(tag.Artist, valStr)
								case "ALBUM":
									tag.Album = valStr
								case "DATE", "ORIGINALDATE":
									if tag.Year == "" {
										tag.Year = parseYear(valStr)
									}
								case "TRACKNUMBER":
									tag.Track = valStr
								case "DISCNUMBER":
									tag.Disc = valStr
								case "LYRICS", "LOCALLYRICS":
									if tag.Lyrics == "" {
										tag.Lyrics = valStr
									}
								}
							}
						}
						pos += l
					}
				}
			}
		}
		off += blen
		if last {
			break
		}
	}
	return tag, dur, nil
}

// keep binary import used in case parsers evolve
var _ = binary.LittleEndian
