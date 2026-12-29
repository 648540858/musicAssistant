//go:build cgo

package app

import (
	"strings"

	"github.com/asticode/go-astiav"
	"musicassistant/internal/transcode"
)

// initAstiavLogging 把内置解码库（FFmpeg）的日志与转码包日志接入 app.log。
// 仅在 cgo 构建中调用有效；!cgo 构建使用同名空桩。
func initAstiavLogging() {
	astiav.SetLogLevel(astiav.LogLevelWarning)
	astiav.SetLogCallback(func(c astiav.Classer, l astiav.LogLevel, format, msg string) {
		msg = strings.TrimSpace(msg)
		// 损坏的封面/帧头在扫描与指纹解码时很常见，但音频解码仍可继续，避免刷屏。
		if shouldSuppressFFmpegLog(msg) {
			return
		}
		logApp("ffmpeg[%d]: %s", l, msg)
	})
	transcode.Logf = func(format string, args ...any) {
		logApp(format, args...)
	}
}

func shouldSuppressFFmpegLog(msg string) bool {
	switch msg {
	case "invalid sync code", "invalid frame header", "decode_frame() failed",
		"Invalid picture type", "Could not read mimetype from an attached picture":
		return true
	}
	if strings.Contains(msg, "Could not find codec parameters for stream") {
		return true
	}
	return false
}
