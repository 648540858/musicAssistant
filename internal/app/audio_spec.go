package app

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
)

// AudioSpec 描述从音频容器头部解析出的播放规格（best-effort）。
// 字段为 0 表示该项未知；解析失败不阻塞扫描，只降级为兜底估算。
type AudioSpec struct {
	SampleRate int // 采样率（Hz）
	BitDepth   int // 位深（仅无损 PCM 可得，DSD/Vorbis 等置 0）
	Channels   int // 声道数
}

// audioSpecSupported 报告该格式是否值得尝试头部解析（用于旧索引回填判断）。
func audioSpecSupported(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "wav", "flac", "dsf", "dff", "aiff", "mp3", "ogg":
		return true
	}
	return false
}

// audioSpecBackfillNeeded 判断旧索引条目是否需要重扫以回填规格/时长。
// DFF 旧索引此前未解析采样率（哨兵 -1）且时长为 0，需要按新解析器刷新一次。
func audioSpecBackfillNeeded(sampleRate int, format string) bool {
	if !audioSpecSupported(format) {
		return false
	}
	if sampleRate == 0 {
		return true
	}
	return format == "dff" && sampleRate < 0
}

// derivedBitrateKbps 由文件大小与时长推算平均码率（kbps）。
// 无损文件的推算码率即真实压缩码率；Duration<=0 时返回 0。
func derivedBitrateKbps(s Song) int {
	if s.Size <= 0 || s.Duration <= 0 {
		return 0
	}
	return int(float64(s.Size) * 8 / 1000 / s.Duration)
}

// readAudioSpec 尽力解析音频文件的容器头部规格。
// 只读取文件头部少量字节；任何异常都静默降级为 (AudioSpec{}, false)。
func readAudioSpec(p string) (AudioSpec, bool) {
	defer func() {
		// 解析 panic 不影响扫描主流程
		_ = recover()
	}()
	st, err := os.Stat(p)
	if err != nil {
		return AudioSpec{}, false
	}
	size := st.Size()
	switch contentFormat(p) {
	case "wav":
		return wavAudioSpec(p, size)
	case "flac":
		return flacAudioSpec(p, size)
	case "dsf":
		return dsfAudioSpec(p, size)
	case "dff":
		return dffAudioSpec(p, size)
	case "aiff":
		return aiffAudioSpec(p, size)
	case "mp3":
		return mp3AudioSpec(p, size)
	case "ogg":
		return oggAudioSpec(p, size)
	}
	return AudioSpec{}, false
}

func openForSpec(p string) (*os.File, int64, bool) {
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, false
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, false
	}
	return f, st.Size(), true
}

// wavAudioSpec 解析 RIFF/WAVE 的 fmt 子块（PCM 或非 PCM 均可读出采样率与位深）。
func wavAudioSpec(p string, size int64) (AudioSpec, bool) {
	f, _, ok := openForSpec(p)
	if !ok {
		return AudioSpec{}, false
	}
	defer f.Close()
	hdr := make([]byte, 12)
	if _, err := f.ReadAt(hdr, 0); err != nil || string(hdr[:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return AudioSpec{}, false
	}
	pos := int64(12)
	for i := 0; i < 256 && pos+8 <= size; i++ {
		ch := make([]byte, 8)
		if _, err := f.ReadAt(ch, pos); err != nil {
			break
		}
		csz := int64(binary.LittleEndian.Uint32(ch[4:8]))
		if string(ch[:4]) == "fmt " {
			if csz < 16 || pos+8+csz > size {
				return AudioSpec{}, false
			}
			body := make([]byte, 16)
			if _, err := f.ReadAt(body, pos+8); err != nil {
				return AudioSpec{}, false
			}
			return AudioSpec{
				Channels:   int(binary.LittleEndian.Uint16(body[2:4])),
				SampleRate: int(binary.LittleEndian.Uint32(body[4:8])),
				BitDepth:   int(binary.LittleEndian.Uint16(body[14:16])),
			}, true
		}
		pos += 8 + csz + (csz & 1)
	}
	return AudioSpec{}, false
}

// flacAudioSpec 解析 STREAMINFO 元数据块：采样率、位深、声道数。
func flacAudioSpec(p string, size int64) (AudioSpec, bool) {
	f, _, ok := openForSpec(p)
	if !ok {
		return AudioSpec{}, false
	}
	defer f.Close()
	base := int64(0)
	var id3hdr [10]byte
	if n, _ := f.ReadAt(id3hdr[:], 0); n >= 10 {
		if l := leadingID3TagLen(id3hdr[:]); l > 0 {
			base = int64(l)
		}
	}
	sig := make([]byte, 4)
	if _, err := f.ReadAt(sig, base); err != nil || string(sig) != "fLaC" {
		return AudioSpec{}, false
	}
	// STREAMINFO 必须是第一个元数据块（类型 0）。
	hb := make([]byte, 4)
	if _, err := f.ReadAt(hb, base+4); err != nil {
		return AudioSpec{}, false
	}
	hdr := beUint32(hb)
	typ := int((hdr >> 24) & 0x7F)
	blen := int64(hdr & 0xFFFFFF)
	if typ != 0 || blen < 18 || base+8+blen > size {
		return AudioSpec{}, false
	}
	n := blen
	if n > 34 {
		n = 34
	}
	payload := make([]byte, n)
	if _, err := f.ReadAt(payload, base+8); err != nil || int64(len(payload)) < n {
		return AudioSpec{}, false
	}
	// 位布局（自 payload 起）：minBlock(16) maxBlock(16) minFrame(24) maxFrame(24) = 80 bit，
	// 随后 sampleRate(20) channels(3, 存 channels-1) bps(5, 存 bps-1) totalSamples(36)。
	// 采样率起始于 bit 80，即 payload[10] 的高 8 位起。
	if n < 14 {
		return AudioSpec{}, false
	}
	if n < 15 {
		return AudioSpec{}, false
	}
	sampleRate := int((uint32(payload[10])<<12 | uint32(payload[11])<<4 | uint32(payload[12])>>4) & 0xFFFFF)
	channels := int((payload[12]>>1)&0x07) + 1 // bit100..102 = payload[12] 的 bit3..1
	// bps 占 5 位：bit103 在 payload[12] 最低位，bit104..107 在 payload[13] 高 4 位。
	bps := int(((payload[12]&1)<<4 | payload[13]>>4)) + 1
	if sampleRate <= 0 || sampleRate > 1000000 || bps <= 0 || bps > 32 {
		return AudioSpec{}, false
	}
	return AudioSpec{SampleRate: sampleRate, BitDepth: bps, Channels: channels}, true
}

// dsfAudioSpec 解析 DSF 的 fmt/dsd 块：采样率与声道数（DSD 位深不适用，置 0）。
// 与 dsfStreamDuration 一致：chunk size 字段为整块长度（含头部）。
func dsfAudioSpec(p string, size int64) (AudioSpec, bool) {
	f, _, ok := openForSpec(p)
	if !ok {
		return AudioSpec{}, false
	}
	defer f.Close()
	ptr, dsfOff, ok, err := dsfHeader(f, size)
	if err != nil || !ok {
		return AudioSpec{}, false
	}
	start := ptr
	if start <= 0 {
		if dsfOff > 0 {
			start = dsfOff + 28 // 跳过 DSD 文件头到达 fmt/dsd 块
		} else {
			start = 28
		}
	}
	var rate, chans int
	for i := 0; i < 8 && start >= 0 && start+12 <= size; i++ {
		hdr := make([]byte, 12)
		if _, err := f.ReadAt(hdr, start); err != nil {
			break
		}
		sz := int64(binary.LittleEndian.Uint64(hdr[4:12]))
		switch string(hdr[:4]) {
		case "fmt ":
			if sz < 12 || start+52 > size {
				return AudioSpec{}, false
			}
			body := make([]byte, 52)
			if _, err := f.ReadAt(body, start); err != nil {
				return AudioSpec{}, false
			}
			// fmt 数据：formatVersion/formatId/channelType/numChannels(u32) + sampleRate(u32) ...
			chans = int(binary.LittleEndian.Uint32(body[24:28]))
			rate = int(binary.LittleEndian.Uint32(body[28:32]))
		case "dsd ":
			if sz < 20 || start+24 > size {
				return AudioSpec{}, false
			}
			body := make([]byte, 12)
			if _, err := f.ReadAt(body, start+12); err != nil {
				return AudioSpec{}, false
			}
			// dsd 数据：channelIdOffset(u32) channelIdCount(u32) numChannels(u32) ...
			if chans == 0 {
				chans = int(binary.LittleEndian.Uint32(body[8:12]))
			}
		case "ID3":
			tsize := int64(syncsafe(hdr[6:10])) + 10
			if hdr[3] == 4 && hdr[5]&0x10 != 0 {
				tsize += 10
			}
			start += tsize
			continue
		default:
			if sz < 8 || sz > 1<<30 {
				break
			}
			start += sz
			continue
		}
		if sz <= 0 {
			break
		}
		start += sz
	}
	if rate <= 0 || rate > 12000000 {
		return AudioSpec{}, false
	}
	return AudioSpec{SampleRate: rate, Channels: chans}, true
}

// aiffAudioSpec 解析 AIFF/AIFC 的 COMM 块（及 AIFC 的扩展采样率、SSND 推算）。
func aiffAudioSpec(p string, size int64) (AudioSpec, bool) {
	f, _, ok := openForSpec(p)
	if !ok {
		return AudioSpec{}, false
	}
	defer f.Close()
	hdr := make([]byte, 12)
	if _, err := f.ReadAt(hdr, 0); err != nil || string(hdr[:4]) != "FORM" {
		return AudioSpec{}, false
	}
	kind := string(hdr[8:12])
	if kind != "AIFF" && kind != "AIFC" {
		return AudioSpec{}, false
	}
	pos := int64(12)
	var channels, sampleSize int
	numSamples := uint64(0)
	var sampleRate int
	var commDone bool
	for i := 0; i < 512 && pos+8 <= size; i++ {
		ch := make([]byte, 8)
		if _, err := f.ReadAt(ch, pos); err != nil {
			break
		}
		cid := string(ch[:4])
		csz := int64(binary.BigEndian.Uint32(ch[4:8]))
		if csz < 0 || pos+8+csz > size {
			break
		}
		if cid == "COMM" {
			// COMM 数据（至少 18 字节）：numChannels(u16) numSamplePoints(u32) sampleSize(u16)
			// 尾部 10 字节为 80 位扩展浮点采样率（AIFF 与 AIFC 均可能携带）。
			if csz < 18 {
				return AudioSpec{}, false
			}
			body := make([]byte, 18)
			if _, err := f.ReadAt(body, pos+8); err != nil {
				return AudioSpec{}, false
			}
			channels = int(binary.BigEndian.Uint16(body[0:2]))
			numSamples = uint64(binary.BigEndian.Uint32(body[2:6]))
			sampleSize = int(binary.BigEndian.Uint16(body[6:8]))
			if r := ext80SampleRate(body[8:18]); r > 0 {
				sampleRate = int(r)
			}
			commDone = true
			break
		}
		pos += 8 + csz + (csz & 1)
	}
	if !commDone || channels <= 0 || sampleSize <= 0 || sampleSize > 64 {
		return AudioSpec{}, false
	}
	_ = numSamples // 采样率只来自 COMM 的 80 位扩展浮点；未知时置 0
	return AudioSpec{SampleRate: sampleRate, BitDepth: sampleSize, Channels: channels}, true
}

// ext80SampleRate 解析 IEEE 754 80 位扩展浮点（AIFF COMM 中的采样率）。
// 布局：b[0]=符号+指数高7位，b[1]=指数低8位，b[2:10]=64位尾数。
func ext80SampleRate(b []byte) float64 {
	if len(b) < 10 {
		return 0
	}
	sign := uint16(b[0]) >> 7 & 1
	exponent := int((uint16(b[0])&0x7F)<<8 | uint16(b[1]))
	mantissa := binary.BigEndian.Uint64(b[2:10])
	if exponent == 0 || mantissa == 0 {
		return 0
	}
	val := math.Ldexp(float64(mantissa), exponent-16383-63)
	if sign != 0 {
		val = -val
	}
	if val <= 0 || val > 1000000 {
		return 0
	}
	return val
}

// mp3AudioSpec 跳过 ID3v2 后解析首个 MPEG 帧头：采样率与码率。
func mp3AudioSpec(p string, size int64) (AudioSpec, bool) {
	f, _, ok := openForSpec(p)
	if !ok {
		return AudioSpec{}, false
	}
	defer f.Close()
	audioStart := int64(0)
	hdr := make([]byte, 10)
	if _, err := f.ReadAt(hdr, 0); err == nil && string(hdr[:3]) == "ID3" && hdr[3] != 0xFF {
		ts := int64(syncsafe(hdr[6:10]))
		audioStart = 10 + ts
		if audioStart > size {
			return AudioSpec{}, false
		}
	}
	probeLen := int64(16 * 1024)
	if size-audioStart < probeLen {
		probeLen = size - audioStart
	}
	if probeLen < 8 {
		return AudioSpec{}, false
	}
	probe := make([]byte, probeLen)
	if _, err := f.ReadAt(probe, audioStart); err != nil {
		return AudioSpec{}, false
	}
	idx := -1
	for i := 0; i+3 < len(probe); i++ {
		if probe[i] == 0xFF && (probe[i+1]&0xE0) == 0xE0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		return AudioSpec{}, false
	}
	b1 := probe[idx+1]
	b2 := probe[idx+2]
	versionBits := (b1 >> 3) & 0x03 // 3=MPEG1, 2=MPEG2, 0=MPEG2.5
	layerVal := (b1 >> 1) & 0x03    // 1=Layer3, 2=Layer2, 3=Layer1
	brIdx := (b2 >> 3) & 0x0F       // byte2: P(1) BBBB(4) SS(2) P(1)
	srIdx := (b2 >> 1) & 0x03
	if brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return AudioSpec{}, false
	}
	var srTable []int
	switch versionBits {
	case 3:
		srTable = []int{44100, 48000, 32000}
	case 2:
		srTable = []int{22050, 24000, 12000}
	case 0:
		srTable = []int{11025, 12000, 8000}
	default:
		return AudioSpec{}, false
	}
	var brTable []int
	isLayer1 := layerVal == 3
	isLayer2 := layerVal == 2
	mpeg1 := versionBits == 3
	switch {
	case mpeg1 && isLayer1:
		brTable = []int{32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448}
	case mpeg1 && isLayer2:
		brTable = []int{32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}
	case mpeg1:
		brTable = []int{32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}
	case isLayer1:
		brTable = []int{32, 56, 80, 96, 112, 128, 160, 192, 224, 256, 288, 320, 352, 384}
	case isLayer2:
		brTable = []int{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}
	default:
		brTable = []int{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}
	}
	if int(brIdx)-1 >= len(brTable) {
		return AudioSpec{}, false
	}
	spec := AudioSpec{SampleRate: srTable[srIdx]}
	// 声道：byte3 的 mode 位（3=单声道，其余按立体声估算）。
	if idx+3 < len(probe) {
		if (probe[idx+3]>>6)&3 == 3 {
			spec.Channels = 1
		} else {
			spec.Channels = 2
		}
	}
	return spec, spec.SampleRate > 0
}

// oggAudioSpec 定位 Vorbis identification header，解析采样率与声道数。
func oggAudioSpec(p string, size int64) (AudioSpec, bool) {
	n := int64(4096)
	if size < n {
		n = size
	}
	if n < 32 {
		return AudioSpec{}, false
	}
	data := make([]byte, n)
	f, _, ok := openForSpec(p)
	if !ok {
		return AudioSpec{}, false
	}
	defer f.Close()
	if _, err := f.ReadAt(data, 0); err != nil {
		return AudioSpec{}, false
	}
	idx := bytesIndexOfBytes(data, []byte("Vorbis"))
	if idx < 0 || idx+15 > len(data) {
		return AudioSpec{}, false
	}
	// identification header: packetType(1)=0x01 "Vorbis"(6) version(4) channels(1) sampleRate(4)
	if data[idx-1] != 0x01 {
		return AudioSpec{}, false
	}
	channels := int(data[idx+10])
	sampleRate := int(binary.LittleEndian.Uint32(data[idx+11 : idx+15]))
	if channels <= 0 || channels > 32 || sampleRate <= 0 || sampleRate > 1000000 {
		return AudioSpec{}, false
	}
	return AudioSpec{SampleRate: sampleRate, Channels: channels}, true
}
