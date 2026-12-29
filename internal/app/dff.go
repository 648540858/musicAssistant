package app

import (
	"encoding/binary"
	"io"
	"os"
)

// dffInfo 是从 DSDIFF（.dff）容器头部解析出的播放信息。
type dffInfo struct {
	SampleRate int
	Channels   int
	Duration   float64
}

// dffLeadingOffset 跳过可选的 ID3v2 前置标签，返回 FRM8 起始偏移。
// 部分工具会在 DFF 前写入 ID3 标签；不跳过时容器探测会失败。
func dffLeadingOffset(f *os.File, size int64) int64 {
	if size < 10 {
		return 0
	}
	var h [10]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return 0
	}
	if string(h[:3]) != "ID3" {
		return 0
	}
	sz := int64(syncsafe(h[6:10]))
	total := int64(10) + sz
	if h[3] == 4 && h[5]&0x10 != 0 {
		total += 10
	}
	if total < 0 || total >= size {
		return 0
	}
	return total
}

// dffParse 解析 DSDIFF（FRM8/DSD）容器的 FS/CHNL 与 FRTE，计算时长。
// DSDIFF chunk 大小均为 64 位大端；DST 压缩文件的时长由 FRTE 帧数 / 75 得到，
// 未压缩文件由 DSD 数据字节数 / (采样率/8 * 声道数) 得到。
func dffParse(f *os.File, size int64) (dffInfo, bool) {
	off := dffLeadingOffset(f, size)
	if off+16 > size {
		return dffInfo{}, false
	}
	hdr, err := readAtExact(f, off, 16)
	if err != nil || len(hdr) < 16 || string(hdr[:4]) != "FRM8" {
		return dffInfo{}, false
	}
	formSize := binary.BigEndian.Uint64(hdr[4:12])
	if formSize < 4 || formSize > uint64(size-off-12) {
		return dffInfo{}, false
	}
	form := string(hdr[12:16])
	if form != "DSD " && form != "DST " {
		return dffInfo{}, false
	}
	end := off + 12 + int64(formSize)
	if end > size {
		end = size
	}

	var info dffInfo
	var dsDataBytes int64
	var dstFrames uint32
	var hasFRTE bool

	var walk func(start, stop int64, depth int) bool
	walk = func(start, stop int64, depth int) bool {
		if depth > 4 {
			return false
		}
		readChunk := func(pos int64) (id string, dataOff, dataSize int64, ok bool) {
			if pos+12 > stop {
				return "", 0, 0, false
			}
			h, err := readAtExact(f, pos, 12)
			if err != nil || len(h) < 12 {
				return "", 0, 0, false
			}
			id = string(h[:4])
			sz := binary.BigEndian.Uint64(h[4:12])
			dataOff = pos + 12
			if sz > uint64(stop-dataOff) {
				return "", 0, 0, false
			}
			return id, dataOff, int64(sz), true
		}
		for pos := start; pos+12 <= stop; {
			id, dataOff, sz, ok := readChunk(pos)
			if !ok {
				return false
			}
			next := dataOff + sz + (sz & 1)
			switch id {
			case "PROP":
				// PROP 体以 4 字节 form type（"SND "）开头，后续为子块。
				if sz >= 4 {
					if ppos := dataOff + 4; ppos <= dataOff+sz {
						walk(ppos, dataOff+sz, depth+1)
					}
				}
			case "FS  ":
				if sz >= 4 {
					b, err := readAtExact(f, dataOff, 4)
					if err == nil && len(b) == 4 {
						if rate := int(binary.BigEndian.Uint32(b)); rate > 0 {
							info.SampleRate = rate
						}
					}
				}
			case "CHNL":
				if sz >= 2 {
					b, err := readAtExact(f, dataOff, 2)
					if err == nil && len(b) == 2 {
						if ch := int(binary.BigEndian.Uint16(b)); ch > 0 {
							info.Channels = ch
						}
					}
				}
			case "DST ":
				// DST 容器内直接包含 FRTE/DSTF 等子块。
				walk(dataOff, dataOff+sz, depth+1)
			case "FRTE":
				if sz >= 4 {
					b, err := readAtExact(f, dataOff, 6)
					if err == nil && len(b) >= 4 {
						dstFrames = binary.BigEndian.Uint32(b[:4])
						hasFRTE = true
					}
				}
			case "DSD ":
				dsDataBytes += sz
			}
			if next <= pos {
				break
			}
			pos = next
		}
		return true
	}
	if !walk(off+16, end, 0) {
		return dffInfo{}, false
	}

	// DST 压缩：FRTE 帧数按 75 帧/秒计（DST 固定帧率），与 FFmpeg iff 解复用器一致。
	if hasFRTE && dstFrames > 0 {
		info.Duration = float64(dstFrames) / 75
	}
	// 未压缩 DSD：按数据字节数与采样率/声道数计算。
	if info.Duration <= 0 && dsDataBytes > 0 && info.SampleRate > 0 && info.Channels > 0 {
		info.Duration = float64(dsDataBytes) * 8 / (float64(info.SampleRate) * float64(info.Channels))
	}
	if info.Duration <= 0 || info.Duration > 7*24*3600 {
		info.Duration = 0
	}
	return info, true
}

// dffFileDuration 返回 DSDIFF（.dff）文件的播放时长（秒；未知为 0）。
func dffFileDuration(p string) float64 {
	f, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	info, ok := dffParse(f, st.Size())
	if !ok {
		return 0
	}
	return info.Duration
}

// dffAudioSpec 解析 DSDIFF 头部规格（采样率声明值、声道数；DSD 无 PCM 位深）。
func dffAudioSpec(p string, size int64) (AudioSpec, bool) {
	f, err := os.Open(p)
	if err != nil {
		return AudioSpec{}, false
	}
	defer f.Close()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return AudioSpec{}, false
	}
	info, ok := dffParse(f, size)
	if !ok || info.SampleRate <= 0 || info.Channels <= 0 {
		return AudioSpec{}, false
	}
	return AudioSpec{SampleRate: info.SampleRate, Channels: info.Channels}, true
}
