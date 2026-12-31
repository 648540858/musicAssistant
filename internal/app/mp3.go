package app

import (
	"bufio"
	"net/http"
	"os"
	"time"
)

// mp3FrameInfo 描述一个 MPEG 音频帧头（4 字节）的解析结果。
type mp3FrameInfo struct {
	sampleRate int
	samples    int // 每帧样本数（决定帧时长）
	length     int // 帧总字节数（含帧头与 padding）
}

// MP3 帧头位域查表（MPEG1 / MPEG2 / MPEG2.5，Layer I/II/III 全表）：
// 仅用于缓存内 seek 时按帧跳过（无需完整解码）。
var (
	mp3BitrateTable = [2][3][15]int{
		// MPEG1：Layer I / II / III（kbps，下标 = bitrate index-1）
		{
			{32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448, 0},
			{32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 0},
			{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0},
		},
		// MPEG2 / MPEG2.5：Layer I / II / III
		{
			{32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256, 0},
			{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},
			{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},
		},
	}
	mp3SampleRateTable = [3][3]int{
		{44100, 48000, 32000}, // MPEG1
		{22050, 24000, 16000}, // MPEG2
		{11025, 12000, 8000},  // MPEG2.5
	}
)

// parseMP3FrameHeader 解析 4 字节 MPEG 音频帧头；非法帧头返回 false。
func parseMP3FrameHeader(h []byte) (mp3FrameInfo, bool) {
	var info mp3FrameInfo
	if len(h) < 4 || h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
		return info, false
	}
	verBits := (h[1] >> 3) & 0x03 // 0=MPEG2.5, 2=MPEG2, 3=MPEG1, 1=保留
	layerBits := (h[1] >> 1) & 0x03 // 0=保留, 1=Layer III, 2=Layer II, 3=Layer I
	if verBits == 1 || layerBits == 0 {
		return info, false
	}
	brIdx := int((h[2] >> 4) & 0x0F)
	srIdx := int((h[2] >> 2) & 0x03)
	if brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return info, false
	}
	padding := int((h[2] >> 1) & 0x01)

	isMPEG1 := verBits == 3
	srRow := 0
	switch verBits {
	case 3:
		srRow = 0
	case 2:
		srRow = 1
	default:
		srRow = 2
	}
	brRow := 1
	if isMPEG1 {
		brRow = 0
	}
	layerIdx := int(layerBits) - 1 // 1=Layer III→0, 2=Layer II→1, 3=Layer I→2
	sampleRate := mp3SampleRateTable[srRow][srIdx]
	// 码率表行顺序为 Layer I/II/III，与 layerIdx（0=Layer III）相反。
	bitrate := mp3BitrateTable[brRow][2-layerIdx][brIdx-1] * 1000
	if sampleRate <= 0 || bitrate <= 0 {
		return info, false
	}
	var samples, length int
	switch layerIdx {
	case 2: // Layer I
		samples = 384
		length = (12*bitrate/sampleRate + padding) * 4
	case 0: // Layer III
		if isMPEG1 {
			samples = 1152
		} else {
			samples = 576
		}
		length = samples/8*bitrate/sampleRate + padding
	default: // Layer II
		samples = 1152
		length = samples/8*bitrate/sampleRate + padding
	}
	if length < 4 {
		return info, false
	}
	info.sampleRate = sampleRate
	info.samples = samples
	info.length = length
	return info, true
}

// mp3MaxResyncScan 单个文件解析时允许跳过的最大非法字节数（防损坏文件全盘扫描）。
const mp3MaxResyncScan = 1 << 20

// skipMP3Frames 从 br 当前位置顺序解析 MPEG 帧，丢弃累计时长仍小于 startMs
// 的帧，使 br 停在 startMs 所在帧的首字节（Peek 不消耗）。帧边界处遇到非法
// 字节向前扫描到下一个合法 sync 字（resync）；无法解析为有效 MP3 帧流时返回 false。
func skipMP3Frames(br *bufio.Reader, startMs int64) bool {
	elapsedMs := 0.0
	frames := 0
	scanned := 0
	for {
		var info mp3FrameInfo
		for {
			b, err := br.Peek(4)
			if err != nil {
				// 文件尾：已正常解析出帧则视为跳过完成（startMs 超过时长），否则文件非法。
				return frames > 0
			}
			v, ok := parseMP3FrameHeader(b)
			if ok {
				info = v
				break
			}
			if _, err := br.Discard(1); err != nil {
				return false
			}
			scanned++
			if scanned > mp3MaxResyncScan {
				return false
			}
		}
		// 首帧且无需跳过（startMs<=0），或累计时长已达目标：保留当前帧。
		if startMs <= 0 || elapsedMs >= float64(startMs) {
			return true
		}
		if _, err := br.Discard(info.length); err != nil {
			return false
		}
		elapsedMs += float64(info.samples) * 1000 / float64(info.sampleRate)
		frames++
	}
}

// serveMP3File 流式服务 MP3（裸 MPEG 帧流）缓存文件；startMs>0 时按帧头解析
// 跳帧（缓存内按时长 seek）。返回 false 表示文件不是可解析的 MP3 帧流且尚未
// 写入响应（调用方可回退到定位转码任务）。
func serveMP3File(w http.ResponseWriter, req *http.Request, path string, startMs int64, src string) bool {
	f, err := os.Open(path)
	if err != nil {
		logApp("播放请求失败: code=404 path=%s cache=%s reason=缓存文件打开失败: %v", src, path, err)
		serveErrorText(w, 404, "open failed")
		return true
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64*1024)
	if !skipMP3Frames(br, startMs) {
		logApp("播放请求失败: code=500 path=%s cache=%s reason=缓存文件损坏（MP3 帧解析失败）", src, path)
		return false
	}
	// Touch mtime for simple LRU eviction.
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	w.Header().Set("Content-Type", mp3ContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.WriteHeader(200)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := br.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return true
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return true
		}
	}
}
