package app

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"musicassistant/internal/transcode"
)

const audioCacheMaxBytes = int64(2 << 30) // 2 GiB LRU cap

// maopContentType MAOP/Opus 播放流的 Content-Type（前端 WebCodecs 自行解帧解码）。
const maopContentType = "application/octet-stream"

// mp3ContentType 裸 MP3 帧流（<audio> 兼容播放路径）的 Content-Type。
const mp3ContentType = "audio/mpeg"

func nativeAudioContentType(ext string) string {
	switch strings.ToLower(ext) {
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".m4a", ".m4b", ".mp4":
		return "audio/mp4"
	case ".ogg", ".oga":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	case ".aac":
		return "audio/aac"
	case ".ape":
		return "audio/x-ape"
	case ".wma":
		return "audio/x-ms-wma"
	case ".aif", ".aiff":
		return "audio/aiff"
	}
	return ""
}

// audioCacheDir 返回转码缓存目录。
func audioCacheDir(dataDir string) string {
	return filepath.Join(dataDir, "audio-cache")
}

func audioCacheKey(s Song, bitrateK int, format string) string {
	if format == "" {
		format = "maop"
	}
	h := sha1.New()
	// v5：缓存键增加输出格式维度（maop/mp3 互不串扰）。
	// v4：输出由 OGG 容器改为 MAOP 分帧流（WebCodecs 直接解码），
	// 提升缓存版本使旧条目失效（旧 .ogg 缓存由 pruneAudioCache 逐步清理）。
	fmt.Fprintf(h, "%s|%d|%d|%s|%d|%s|v5", s.Path, s.Size, s.MTime, s.Format, bitrateK, format)
	return hex.EncodeToString(h.Sum(nil))
}

type transcodeJob struct {
	done     chan struct{}
	partPath string
	err      error
}

var (
	transcodeMu   sync.Mutex
	transcodeJobs = map[string]*transcodeJob{}
	audioErrMu    sync.Mutex
	lastAudioErrs = map[string]string{}
)

func setAudioError(path, msg string) {
	audioErrMu.Lock()
	if msg == "" {
		delete(lastAudioErrs, path)
	} else {
		lastAudioErrs[path] = msg
	}
	audioErrMu.Unlock()
}

func getAudioError(path string) string {
	audioErrMu.Lock()
	defer audioErrMu.Unlock()
	return lastAudioErrs[path]
}

// serveMaopFile 流式服务 MAOP/Opus 缓存文件；startMs>0 时跳过前 N 个 20ms 包
// （缓存内按时长 seek）。头部校验避免损坏文件被当作有效流服务。
func serveMaopFile(w http.ResponseWriter, req *http.Request, path string, startMs int64, src string) {
	f, err := os.Open(path)
	if err != nil {
		logApp("播放请求失败: code=404 path=%s cache=%s reason=缓存文件打开失败: %v", src, path, err)
		serveErrorText(w, 404, "open failed")
		return
	}
	defer f.Close()
	var hdr [transcode.MAOPHeaderSize]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[:4]) != transcode.MAOPMagic || hdr[4] != 1 {
		logApp("播放请求失败: code=500 path=%s cache=%s reason=缓存文件损坏（头部校验失败）", src, path)
		serveErrorText(w, 500, "缓存文件损坏")
		return
	}
	// 跳包：缓存内 seek（每包 20ms）。使用顺序缓冲读代替逐包 Read+Seek，
	// 把 O(seek 秒数) 次的系统调用降为少量顺序读取，显著缩短缓存命中时的 seek 延迟。
	br := bufio.NewReaderSize(f, 64*1024)
	for i := int64(0); i < startMs/transcode.MAOPPacketMs; i++ {
		var l [4]byte
		if _, err := io.ReadFull(br, l[:]); err != nil {
			logApp("播放请求失败: code=500 path=%s cache=%s reason=缓存文件损坏（包长读取失败，文件被截断）", src, path)
			serveErrorText(w, 500, "缓存文件损坏")
			return
		}
		plen := binary.LittleEndian.Uint32(l[:])
		if plen == 0 || plen > 4*1024*1024 {
			logApp("播放请求失败: code=500 path=%s cache=%s reason=缓存文件损坏（包长异常: %d）", src, path, plen)
			serveErrorText(w, 500, "缓存文件损坏")
			return
		}
		if _, err := br.Discard(int(plen)); err != nil {
			logApp("播放请求失败: code=500 path=%s cache=%s reason=缓存文件损坏（跳包跳过失败）", src, path)
			serveErrorText(w, 500, "缓存文件损坏")
			return
		}
	}
	// Touch mtime for simple LRU eviction.
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	w.Header().Set("Content-Type", maopContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.WriteHeader(200)
	// 响应流包含头部（前端据此校验参数），随后是包体（可能已按 startMs 跳过前 N 包）。
	flusher, _ := w.(http.Flusher)
	if _, err := w.Write(hdr[:]); err != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}
	buf := make([]byte, 32*1024)
	for {
		n, rerr := br.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

// waitPartFile 等待转码任务创建并写出 part 文件（转码异步启动）；
// 任务已失败或超时时返回错误。
func waitPartFile(path string, job *transcodeJob, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-job.done:
			if job.err != nil {
				return job.err
			}
			if st, err := os.Stat(path); err == nil && st.Size() > 0 {
				return nil
			}
			return errors.New("音频转码输出不可用")
		default:
		}
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("音频转码启动超时")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startTranscodeJob(a *App, s Song, finalPath, key string, bitrateK int, startMs int64, format string, cache bool) (*transcodeJob, error) {
	if !transcode.InProcessAvailable() {
		return nil, errors.New("当前构建未启用内置音频解码（需要 cgo 构建）")
	}
	cacheDir := filepath.Dir(finalPath)
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return nil, err
	}
	partPath := finalPath + fmt.Sprintf(".part.%d", time.Now().UnixNano())
	job := &transcodeJob{done: make(chan struct{}), partPath: partPath}
	transcodeMu.Lock()
	transcodeJobs[key] = job
	transcodeMu.Unlock()
	logApp("音频转码开始: path=%s start_ms=%d bitrate=%dk fmt=%s cache=%t", s.Path, startMs, bitrateK, format, cache)

	go func() {
		err := transcodeToFile(a, s, partPath, bitrateK, startMs, format)
		if err == nil && cache {
			if _, statErr := os.Stat(partPath); statErr != nil {
				err = statErr
			} else if err = os.Rename(partPath, finalPath); err == nil {
				pruneAudioCache(cacheDir, audioCacheMaxBytes)
			}
		}
		if err != nil || !cache {
			// 失败或 seek 转码（不入缓存）：清理 part 文件。
			_ = os.Remove(partPath)
		}
		job.err = err
		if err != nil {
			setAudioError(s.Path, err.Error())
			logApp("音频转码失败: path=%s err=%v", s.Path, err)
		} else {
			logApp("音频转码完成: path=%s start_ms=%d cache=%t", s.Path, startMs, cache)
		}
		transcodeMu.Lock()
		delete(transcodeJobs, key)
		transcodeMu.Unlock()
		close(job.done)
	}()
	return job, nil
}

// transcodeToFile 把音频转码到 outPath（format 为 "maop" 时输出 MAOP/Opus 流，
// "mp3" 时输出裸 MP3 帧流）：使用内置 go-astiav 解码，
// 不做外部 ffmpeg CLI 回退；输入预处理（ID3 剥离 / FLAC 修复）在此完成。
func transcodeToFile(a *App, s Song, outPath string, bitrateK int, startMs int64, format string) error {
	if !transcode.InProcessAvailable() {
		return transcode.ErrUnsupported
	}
	input, cleanup, err := prepareTranscodeInput(s.Path)
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}
	if format == "mp3" {
		if err := transcode.TranscodeToMP3(input, outPath, bitrateK*1000, startMs); err != nil {
			return fmt.Errorf("内置转码失败: %w", err)
		}
		return nil
	}
	if err := transcode.TranscodeToOpus(input, outPath, bitrateK*1000, startMs); err != nil {
		return fmt.Errorf("内置转码失败: %w", err)
	}
	return nil
}

// prepareTranscodeInput 准备转码输入：dsf/dff/ape 剥离前置 ID3（这些容器
// 无法带着前置 ID3 解析），修复元数据块顺序错误的 FLAC（严格解码器会拒绝）。
// 返回实际用于转码的路径与清理函数（可能为 nil）。
func prepareTranscodeInput(path string) (string, func(), error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".dsf" || ext == ".dff" || ext == ".ape" {
		if _, hasID3, err := leadingID3Offset(path); err == nil && hasID3 {
			tmp, err := stripLeadingID3ToTemp(path)
			if err != nil {
				return "", nil, err
			}
			return tmp, func() { _ = os.Remove(tmp) }, nil
		}
	} else if ext == ".flac" && flacNeedsRepair(path) {
		tmp, err := repairFLACToTemp(path)
		if err != nil {
			return "", nil, err
		}
		return tmp, func() { _ = os.Remove(tmp) }, nil
	}
	return path, nil, nil
}

func leadingID3Offset(path string) (int64, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	var hdr [10]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0, false, err
	}
	if string(hdr[:3]) != "ID3" {
		return 0, false, nil
	}
	sz := int64(hdr[6]&0x7f)<<21 | int64(hdr[7]&0x7f)<<14 | int64(hdr[8]&0x7f)<<7 | int64(hdr[9]&0x7f)
	total := int64(10) + sz
	if hdr[3] == 4 && hdr[5]&0x10 != 0 {
		total += 10
	}
	return total, true, nil
}

func pruneAudioCache(dir string, maxBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path  string
		size  int64
		mtime time.Time
	}
	items := []item{}
	var total int64
	for _, e := range entries {
		// 清理转码缓存（.maop/.mp3 为当前格式；.ogg 为旧格式遗留条目）。
		name := e.Name()
		if e.IsDir() || (!strings.HasSuffix(name, ".maop") && !strings.HasSuffix(name, ".ogg") && !strings.HasSuffix(name, ".mp3")) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, item{path: filepath.Join(dir, e.Name()), size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
	}
	if total <= maxBytes {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mtime.Before(items[j].mtime) })
	for _, it := range items {
		if total <= maxBytes {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}

func followAudioPart(w http.ResponseWriter, req *http.Request, path string, job *transcodeJob, src string, contentType string) {
	// The part file is already present with data before this is called.
	f, err := os.Open(path)
	if err != nil {
		logApp("播放请求失败: code=500 path=%s part=%s reason=音频转码输出打开失败: %v", src, path, err)
		serveErrorText(w, 500, "音频转码输出打开失败")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.WriteHeader(200)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	clientOK := true
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			if clientOK {
				if _, werr := w.Write(buf[:n]); werr != nil {
					clientOK = false
				} else if flusher != nil {
					flusher.Flush()
				}
			}
		}
		if rerr == io.EOF {
			select {
			case <-job.done:
				// Drain any remaining bytes written before the transcoder closed.
				for {
					n, e := f.Read(buf)
					if n > 0 && clientOK {
						if _, werr := w.Write(buf[:n]); werr != nil {
							clientOK = false
						} else if flusher != nil {
							flusher.Flush()
						}
					}
					if e != nil {
						break
					}
				}
				// 转码中途失败的错误已由转码任务记录到 app.log 与 lastAudioErrs，
				// 这里直接结束响应即可（无需再把错误暴露给前端）。
				return
			default:
				time.Sleep(25 * time.Millisecond)
				continue
			}
		}
		if rerr != nil {
			return
		}
	}
}

func audioDownloadHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		serveErrorText(w, 404, "song not found")
		return
	}
	f, err := os.Open(s.Path)
	if err != nil {
		msg := friendlyReadError(s.Path, err)
		logApp("下载打开文件失败: path=%s err=%v", s.Path, err)
		serveErrorText(w, 404, msg)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		serveErrorText(w, 500, "stat failed")
		return
	}
	name := filepath.Base(s.Path)
	ct := nativeAudioContentType(strings.ToLower(filepath.Ext(s.Path)))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	fallback := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	fallback = strings.TrimSpace(fallback)
	if fallback == "" || fallback == "_" {
		fallback = "download" + strings.ToLower(filepath.Ext(s.Path))
	}
	escaped := url.PathEscape(name)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", fallback, escaped))
	http.ServeContent(w, req, name, st.ModTime(), f)
}

// audioNativeHandler 内联服务曲库原始音频文件（支持 Range/206）。
// 供非安全环境 / 无 WebCodecs 时的原生 <audio> 播放路径使用：
// 不做格式白名单（能否播由前端 canPlayType 判定），与 /api/download 的区别是
// 使用 inline 而非 attachment，并允许回收站试听。
func audioNativeHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		if ts, ok := trashPreviewSong(a, p); ok {
			s = ts
		} else {
			serveErrorText(w, 404, "song not found")
			return
		}
	}
	f, err := os.Open(s.Path)
	if err != nil {
		msg := friendlyReadError(s.Path, err)
		logApp("原生播放打开文件失败: path=%s err=%v", s.Path, err)
		serveErrorText(w, 404, msg)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		serveErrorText(w, 500, "stat failed")
		return
	}
	ct := nativeAudioContentType(strings.ToLower(filepath.Ext(s.Path)))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("ETag", fmt.Sprintf(`"%x-%x"`, st.Size(), st.ModTime().UnixNano()))
	http.ServeContent(w, req, filepath.Base(s.Path), st.ModTime(), f)
}

// audioStreamHandler 提供 MAOP/Opus（或裸 MP3）播放流：所有受支持格式均在进程内转码
// （MAOP：48kHz Opus，每包 20ms，由前端 WebCodecs 直接解码；MP3：48kHz CBR 裸帧流，
// 供非安全/无 WebCodecs 环境的 <audio> 回退播放）。fmt 参数：maop（默认）| mp3。
// start（毫秒）支持按时长 seek：已有缓存文件时按包/帧跳过，未缓存时启动带定位的
// 转码任务并流式输出。
func audioStreamHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		// 回收站内的音频文件不在曲库索引中，允许试听（路径限定在应用回收站内）。
		if ts, ok := trashPreviewSong(a, p); ok {
			s = ts
		} else {
			logApp("播放请求失败: code=404 path=%s reason=song not found（曲库索引未命中且不在回收站）", p)
			serveErrorText(w, 404, "song not found")
			return
		}
	}
	if !transcode.InProcessAvailable() {
		logApp("播放请求失败: code=501 path=%s reason=内置解码不可用（非 cgo 构建）", s.Path)
		serveErrorText(w, 501, "当前构建未启用内置音频解码（需要 cgo 构建）")
		return
	}
	if !supportedFormat(s.Path) {
		logApp("播放请求失败: code=415 path=%s reason=不支持的音频格式:%s", s.Path, strings.ToUpper(formatName(s.Path)))
		serveErrorText(w, 415, "不支持的音频格式: "+strings.ToUpper(formatName(s.Path)))
		return
	}

	format := "maop"
	if v := strings.ToLower(queryValue(req, "fmt")); v != "" && v != "maop" {
		if v != "mp3" {
			serveErrorText(w, 400, "不支持的播放格式: "+queryValue(req, "fmt"))
			return
		}
		format = v
	}
	startMs := int64(0)
	if v := queryValue(req, "start"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			startMs = n
		}
	}
	// 对齐到 20ms 包网格；已知时长时钳制到曲目末尾。
	snap := startMs / transcode.MAOPPacketMs * transcode.MAOPPacketMs
	if s.Duration > 0 && float64(snap) >= s.Duration*1000 {
		snap = int64(s.Duration*1000) / transcode.MAOPPacketMs * transcode.MAOPPacketMs
	}

	cacheDir := audioCacheDir(a.DataDir)
	bitrateK := a.currentPreviewBitrate()
	key := audioCacheKey(s, bitrateK, format)
	cacheExt := ".maop"
	contentType := maopContentType
	if format == "mp3" {
		cacheExt = ".mp3"
		contentType = mp3ContentType
	}
	finalPath := filepath.Join(cacheDir, key+cacheExt)
	// serveCached 服务缓存文件；返回 false 表示缓存文件损坏且尚未写响应
	// （此时回退到转码任务重新生成）。
	serveCached := func(start int64) bool {
		if format == "mp3" {
			return serveMP3File(w, req, finalPath, start, s.Path)
		}
		serveMaopFile(w, req, finalPath, start, s.Path)
		return true
	}

	if snap <= 0 {
		if _, err := os.Stat(finalPath); err == nil {
			if serveCached(0) {
				return
			}
			// 缓存文件损坏：删除后重新转码。
			_ = os.Remove(finalPath)
		}
		transcodeMu.Lock()
		job := transcodeJobs[key]
		transcodeMu.Unlock()
		if job == nil {
			newJob, err := startTranscodeJob(a, s, finalPath, key, bitrateK, 0, format, true)
			if err != nil {
				logApp("播放请求失败: code=500 path=%s reason=%v", s.Path, err)
				serveErrorText(w, 500, err.Error())
				return
			}
			job = newJob
		}
		// 等待 part 文件创建并写出后，边转码边流式播放（秒播：不等转码完成）。
		if err := waitPartFile(job.partPath, job, 15*time.Second); err != nil {
			logApp("播放请求失败: code=500 path=%s reason=%v", s.Path, err)
			serveErrorText(w, 500, err.Error())
			return
		}
		followAudioPart(w, req, job.partPath, job, s.Path, contentType)
		return
	}

	// seek：已有缓存文件 → 按包/帧跳过；否则（或缓存损坏）启动带定位的转码任务
	// （不入缓存）并流式输出。
	if _, err := os.Stat(finalPath); err == nil {
		if serveCached(snap) {
			return
		}
	}
	jobKey := fmt.Sprintf("%s|s%d", key, snap)
	transcodeMu.Lock()
	job := transcodeJobs[jobKey]
	transcodeMu.Unlock()
	if job == nil {
		newJob, err := startTranscodeJob(a, s, finalPath, jobKey, bitrateK, snap, format, false)
		if err != nil {
			logApp("播放请求失败: code=500 path=%s reason=%v", s.Path, err)
			serveErrorText(w, 500, err.Error())
			return
		}
		job = newJob
	}
	if err := waitPartFile(job.partPath, job, 15*time.Second); err != nil {
		logApp("播放请求失败: code=500 path=%s reason=%v", s.Path, err)
		serveErrorText(w, 500, err.Error())
		return
	}
	followAudioPart(w, req, job.partPath, job, s.Path, contentType)
}

func flacNeedsRepair(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var h [8]byte
	if _, err := io.ReadFull(f, h[:]); err != nil {
		return false
	}
	if string(h[:4]) != "fLaC" {
		return false
	}
	return (h[4] & 0x7f) != 0
}

func repairedFLACBytes(data []byte) ([]byte, error) {
	frames, ok := parseFLACFrames(data)
	if !ok || len(frames) == 0 {
		return nil, fmt.Errorf("invalid FLAC metadata")
	}
	audioStart := 4
	for _, f := range frames {
		audioStart += 4 + len(f.Payload)
	}
	if audioStart > len(data) {
		return nil, fmt.Errorf("invalid FLAC metadata size")
	}
	ordered := []FLACFrame{}
	for _, f := range frames {
		if f.Type == 0 {
			ordered = append(ordered, f)
			break
		}
	}
	if len(ordered) == 0 {
		return nil, fmt.Errorf("FLAC STREAMINFO block missing")
	}
	for _, f := range frames {
		if f.Type != 0 {
			ordered = append(ordered, f)
		}
	}
	var buf bytes.Buffer
	buf.WriteString("fLaC")
	for i, f := range ordered {
		size := len(f.Payload)
		if size > 0xFFFFFF {
			return nil, fmt.Errorf("FLAC metadata block too large")
		}
		hdr := (uint32(f.Type&0x7F) << 24) | uint32(size&0xFFFFFF)
		if i == len(ordered)-1 {
			hdr |= 0x80000000
		}
		buf.Write(beU32(hdr))
		buf.Write(f.Payload)
	}
	buf.Write(data[audioStart:])
	return buf.Bytes(), nil
}

func repairFLACToTemp(src string) (string, error) {
	data, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	fixed, err := repairedFLACBytes(data)
	if err != nil {
		return "", err
	}
	out, err := os.CreateTemp("", "musicassistant-flac-*.flac")
	if err != nil {
		return "", err
	}
	tmp := out.Name()
	if _, err := out.Write(fixed); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

func repairFLACInPlace(src string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	fixed, err := repairedFLACBytes(data)
	if err != nil {
		return err
	}
	return writeTempRename(src, fixed)
}

// stripLeadingID3ToTemp copies the payload after a leading ID3 tag to a temp file.
// 内置 FFmpeg 解复用器需要可 seek 的输入（APE 等容器带前置 ID3 时）。
func stripLeadingID3ToTemp(src string) (string, error) {
	off, has, err := leadingID3Offset(src)
	if err != nil {
		return "", err
	}
	if !has {
		return src, nil
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	if _, err := in.Seek(off, io.SeekStart); err != nil {
		return "", err
	}
	ext := filepath.Ext(src)
	out, err := os.CreateTemp("", "musicassistant-audio-*"+ext)
	if err != nil {
		return "", err
	}
	tmp := out.Name()
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}
