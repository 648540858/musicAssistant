package app

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
)

// Run 是应用入口：解析命令行参数并启动服务；由 cmd/musicassistant 调用。
func Run() {
	roots := []string{}
	port := ""
	dataDir := ""
	providers := []string{}
	proxy := ""
	overwrite := "missing"
	baseUrl := ""
	sock := ""
	ffmpegPath := ""
	logDir := ""

	args := os.Args
	i := 1
	for i < len(args) {
		a := args[i]
		if a == "--root" || a == "-r" {
			if i+1 < len(args) {
				roots = append(roots, args[i+1])
				i += 2
				continue
			}
		} else if a == "--port" || a == "-p" {
			if i+1 < len(args) {
				port = args[i+1]
				i += 2
				continue
			}
		} else if a == "--socket" {
			if i+1 < len(args) {
				sock = args[i+1]
				i += 2
				continue
			}
		} else if a == "--data-dir" || a == "-d" {
			if i+1 < len(args) {
				dataDir = args[i+1]
				i += 2
				continue
			}
		} else if a == "--provider" {
			if i+1 < len(args) {
				providers = append(providers, splitProviders(args[i+1])...)
				i += 2
				continue
			}
		} else if a == "--proxy" {
			if i+1 < len(args) {
				proxy = args[i+1]
				i += 2
				continue
			}
		} else if a == "--overwrite" {
			if i+1 < len(args) {
				overwrite = args[i+1]
				i += 2
				continue
			}
		} else if a == "--base-url" {
			if i+1 < len(args) {
				baseUrl = args[i+1]
				i += 2
				continue
			}
		} else if a == "--ffmpeg" {
			if i+1 < len(args) {
				ffmpegPath = args[i+1]
				i += 2
				continue
			}
		} else if a == "--log-dir" {
			if i+1 < len(args) {
				logDir = args[i+1]
				i += 2
				continue
			}
		} else if a == "--fnmusic-url" {
			if i+1 < len(args) {
				configuredFnMusicURL = args[i+1]
				i += 2
				continue
			}
		} else if a == "--fnmusic-user" || a == "--fnmusic-username" {
			if i+1 < len(args) {
				configuredFnMusicUser = args[i+1]
				i += 2
				continue
			}
		} else if a == "--fnmusic-pass" || a == "--fnmusic-password" {
			if i+1 < len(args) {
				configuredFnMusicPass = args[i+1]
				i += 2
				continue
			}
		} else if a == "--help" || a == "-h" {
			printHelp()
			return
		} else if strings.HasPrefix(a, "--root=") {
			roots = append(roots, strings.TrimPrefix(a, "--root="))
		} else if strings.HasPrefix(a, "--port=") {
			port = strings.TrimPrefix(a, "--port=")
		} else if strings.HasPrefix(a, "--data-dir=") {
			dataDir = strings.TrimPrefix(a, "--data-dir=")
		} else if strings.HasPrefix(a, "--provider=") {
			providers = append(providers, splitProviders(strings.TrimPrefix(a, "--provider="))...)
		} else if strings.HasPrefix(a, "--proxy=") {
			proxy = strings.TrimPrefix(a, "--proxy=")
		} else if strings.HasPrefix(a, "--overwrite=") {
			overwrite = strings.TrimPrefix(a, "--overwrite=")
		} else if strings.HasPrefix(a, "--base-url=") {
			baseUrl = strings.TrimPrefix(a, "--base-url=")
		} else if strings.HasPrefix(a, "--ffmpeg=") {
			ffmpegPath = strings.TrimPrefix(a, "--ffmpeg=")
		} else if strings.HasPrefix(a, "--log-dir=") {
			logDir = strings.TrimPrefix(a, "--log-dir=")
		} else if strings.HasPrefix(a, "--fnmusic-url=") {
			configuredFnMusicURL = strings.TrimPrefix(a, "--fnmusic-url=")
		} else if strings.HasPrefix(a, "--fnmusic-user=") {
			configuredFnMusicUser = strings.TrimPrefix(a, "--fnmusic-user=")
		} else if strings.HasPrefix(a, "--fnmusic-username=") {
			configuredFnMusicUser = strings.TrimPrefix(a, "--fnmusic-username=")
		} else if strings.HasPrefix(a, "--fnmusic-pass=") {
			configuredFnMusicPass = strings.TrimPrefix(a, "--fnmusic-pass=")
		} else if strings.HasPrefix(a, "--fnmusic-password=") {
			configuredFnMusicPass = strings.TrimPrefix(a, "--fnmusic-password=")
		}
		i++
	}

	if len(roots) == 0 {
		roots = []string{"."}
	}
	if dataDir == "" {
		dataDir = ".musicassistant-cache"
	}
	if port == "" {
		port = "127.0.0.1:8080"
	}

	configuredLogDir = logDir
	a := initApp(roots, dataDir, providers, proxy, overwrite, baseUrl)
	a.FFmpeg = ffmpegPath
	if ff := resolveFFmpeg(a.FFmpeg); ff != "" {
		logApp("检测到 ffmpeg: %s（DSF/APE 等格式可转码播放）", ff)
	} else {
		logApp("未检测到 ffmpeg：DSF/APE 等需转码的格式无法播放（其他格式不受影响）；可用 --ffmpeg 指定路径或在系统中安装 ffmpeg")
	}
	globalApp = &a
	// Library data is loaded from SQLite immediately; scanning is triggered
	// asynchronously from the UI so the gateway socket is ready right away.
	// 启动后异步清理过期操作记录与回收站文件（保留期为 0 时跳过）。
	purgeExpiredDataAsync(globalApp)

	server := http.Server{Addr: port}
	h := &WebHandler{App: globalApp}
	server.Handler = h

	if sock != "" {
		// Unix socket gateway mode for fnOS
		_ = os.Remove(sock)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			print("listen unix socket: " + fmt.Sprintf("%v", err))
			return
		}
		_ = os.Chmod(sock, 0o666)
		print("MusicAssistant listening on unix:" + sock)
		err = http.Serve(ln, server.Handler)
		if err != nil {
			print("server: " + fmt.Sprintf("%v", err))
		}
		return
	}

	print("MusicAssistant listening on " + port)
	err := http.ListenAndServe(server.Addr, server.Handler)
	if err != nil {
		print("server: " + fmt.Sprintf("%v", err))
	}
}

func print(s string) {
	fmt.Println(s)
}

func splitProviders(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func printHelp() {
	print(`MusicAssistant

Usage: go run . --root /path/to/music --port 127.0.0.1:8080

Options:
  --root PATH              music root, repeatable
  --port HOST:PORT         listen address
  --socket FILE            accepted but currently uses port fallback
  --data-dir DIR           index/cache directory
  --provider qq,kugou,netease,kuwo      provider order
  --proxy URL              provider proxy, best-effort
  --overwrite missing      missing | all | replace
  --base-url /app/name     route base path
  --ffmpeg PATH            custom ffmpeg binary for audio streaming transcode
  --log-dir DIR            log directory (fnOS app data share: musicassistant/logs)
  --fnmusic-url URL        飞牛音乐地址（也可在页面“飞牛音乐”中配置或使用 data-dir/fnmusic.json）
  --fnmusic-user USER      飞牛音乐独立账号用户名
  --fnmusic-pass PASS      飞牛音乐独立账号密码`)
}
