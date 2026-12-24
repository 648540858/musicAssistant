package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const audioCacheMaxBytes = int64(2 << 30) // 2 GiB LRU cap

func resolveFFmpeg(configured string) string {
	cands := []string{}
	if strings.TrimSpace(configured) != "" {
		cands = append(cands, strings.TrimSpace(configured))
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		cands = append(cands, filepath.Join(dir, "ffmpeg"), filepath.Join(dir, "bin", "ffmpeg"))
	}
	cands = append(cands,
		"/home/lin/soft/ffmpeg/ffmpeg",
		"/usr/bin/ffmpeg",
		"/usr/local/bin/ffmpeg",
	)
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Mode()&0111 != 0 {
			return c
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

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

func audioCacheDir(dataDir string) string {
	return filepath.Join(dataDir, "audio-cache")
}

func audioCacheKey(s Song, bitrate string) string {
	h := sha1.New()
	fmt.Fprintf(h, "%s|%d|%d|%s|%s|v2", s.Path, s.Size, s.MTime, s.Format, bitrate)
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

func serveAudioFile(w http.ResponseWriter, req *http.Request, path string) {
	f, err := os.Open(path)
	if err != nil {
		serveErrorText(w, 404, "open failed")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		serveErrorText(w, 500, "stat failed")
		return
	}
	// Touch mtime for simple LRU eviction.
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, req, filepath.Base(path), st.ModTime(), f)
}

func startTranscodeJob(a *App, s Song, finalPath, key, bitrate string) (*transcodeJob, error) {
	ff := resolveFFmpeg(a.FFmpeg)
	if ff == "" {
		return nil, errors.New("未找到 ffmpeg，无法播放此格式")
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

	go func() {
		err := runFFmpegToFile(ff, s, partPath, bitrate)
		if err == nil && partPath != "" {
			if _, statErr := os.Stat(partPath); statErr != nil {
				err = statErr
			} else if err = os.Rename(partPath, finalPath); err == nil {
				pruneAudioCache(cacheDir, audioCacheMaxBytes)
			}
		}
		if err != nil {
			_ = os.Remove(partPath)
		}
		job.err = err
		if err != nil {
			setAudioError(s.Path, err.Error())
			logApp("音频转码失败: path=%s err=%v", s.Path, err)
		}
		transcodeMu.Lock()
		delete(transcodeJobs, key)
		transcodeMu.Unlock()
		close(job.done)
	}()
	return job, nil
}

func runFFmpegToFile(ff string, s Song, outPath, bitrate string) error {
	ext := strings.ToLower(filepath.Ext(s.Path))
	args := []string{"-v", "error"}
	var tempInput string
	var cleanup func()
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()
	if ext == ".dsf" || ext == ".dff" || ext == ".ape" {
		if _, hasID3, err := leadingID3Offset(s.Path); err == nil && hasID3 {
			// These containers are not seekable through a pipe and ffmpeg cannot
			// parse a leading ID3 tag. Strip it to a seekable temp file.
			tmp, err := stripLeadingID3ToTemp(s.Path)
			if err != nil {
				return err
			}
			tempInput = tmp
			cleanup = func() { _ = os.Remove(tmp) }
			args = append(args, "-i", tempInput)
		} else {
			args = append(args, "-i", s.Path)
		}
	} else if ext == ".flac" && flacNeedsRepair(s.Path) {
		// Older versions wrote the VORBIS_COMMENT block before STREAMINFO,
		// which strict decoders like ffmpeg reject. Repair into a temp file
		// for playback without touching the source file.
		tmp, err := repairFLACToTemp(s.Path)
		if err != nil {
			return err
		}
		tempInput = tmp
		cleanup = func() { _ = os.Remove(tmp) }
		args = append(args, "-i", tempInput)
	} else {
		args = append(args, "-i", s.Path)
	}
	args = append(args,
		"-vn", "-map", "0:a:0",
		"-f", "mp3", "-acodec", "libmp3lame", "-b:a", bitrate,
		"-y", outPath,
	)
	cmd := exec.Command(ff, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return fmt.Errorf("ffmpeg: %v %s", err, msg)
	}
	return nil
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
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mp3") {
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

func followAudioPart(w http.ResponseWriter, req *http.Request, path string, job *transcodeJob) {
	// The part file is already present with data before this is called.
	f, err := os.Open(path)
	if err != nil {
		serveErrorText(w, 500, "音频转码输出打开失败")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "audio/mpeg")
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
				// Drain any remaining bytes written before ffmpeg closed.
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
						return
					}
				}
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

// transcodeFormatSelected 判断文件是否属于设置中勾选了转码播放的格式；
// 勾选的格式转码为 MP3 预览流播放，未勾选（或未知格式）直接输出原始文件。
func (a *App) transcodeFormatSelected(path string) bool {
	if !supportedFormat(path) {
		return false
	}
	format := formatName(path)
	for _, f := range a.currentTranscodeFormats() {
		if f == format {
			return true
		}
	}
	return false
}

func audioStreamHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		// 回收站内的音频文件不在曲库索引中，允许试听（路径限定在应用回收站内）。
		if ts, ok := trashPreviewSong(a, p); ok {
			s = ts
		} else {
			serveErrorText(w, 404, "song not found")
			return
		}
	}
	ext := strings.ToLower(filepath.Ext(s.Path))

	// 勾选转码的格式：压缩为 MP3 缓存预览流播放（自动缓存，不修改原始音频）。
	if a.transcodeFormatSelected(s.Path) {
		if resolveFFmpeg(a.FFmpeg) == "" {
			serveErrorText(w, 501, "当前格式需要 ffmpeg 转码播放，但未找到 ffmpeg")
			return
		}
		cacheDir := audioCacheDir(a.DataDir)
		bitrate := fmt.Sprintf("%dk", a.currentPreviewBitrate())
		key := audioCacheKey(s, bitrate)
		finalPath := filepath.Join(cacheDir, key+".mp3")
		if _, err := os.Stat(finalPath); err == nil {
			serveAudioFile(w, req, finalPath)
			return
		}
		transcodeMu.Lock()
		job := transcodeJobs[key]
		transcodeMu.Unlock()
		if job == nil {
			newJob, err := startTranscodeJob(a, s, finalPath, key, bitrate)
			if err != nil {
				serveErrorText(w, 500, err.Error())
				return
			}
			job = newJob
		}
		// Wait up to 8s for the transcode to fully finish so the browser can seek
		// and gets a Content-Length. Long transcodes fall back to streaming.
		deadline := time.Now().Add(8 * time.Second)
		for {
			select {
			case <-job.done:
				if job.err != nil {
					msg := "音频转码失败: " + job.err.Error()
					serveErrorText(w, 500, msg)
					return
				}
				serveAudioFile(w, req, finalPath)
				return
			default:
			}
			if time.Now().After(deadline) {
				if st, err := os.Stat(job.partPath); err == nil && st.Size() > 0 {
					followAudioPart(w, req, job.partPath, job)
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	// 未勾选转码：直接输出原始文件。
	f, err := os.Open(s.Path)
	if err != nil {
		msg := friendlyReadError(s.Path, err)
		setAudioError(s.Path, msg)
		logApp("播放打开文件失败: path=%s err=%v", s.Path, err)
		serveErrorText(w, 404, msg)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		serveErrorText(w, 500, "stat failed")
		return
	}
	ct := nativeAudioContentType(ext)
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, req, filepath.Base(s.Path), st.ModTime(), f)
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
// Used for APE where ffmpeg's demuxer needs to seek.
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
