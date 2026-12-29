// Package transcode 提供进程内音频转码（FLAC/DSD/APE/WMA 等 → MAOP/Opus 流），
// 基于 go-astiav（FFmpeg C bindings，静态链接最小化构建的 FFmpeg n9.0 + libopus）。
// 输出为 MAOP 分帧格式（"MAOP" 头 + uint32le 长度前缀的 20ms Opus 包），
// 供前端 WebCodecs AudioDecoder 直接解码，无需容器解复用。
//
// 实现仅在 cgo 构建中可用（transcode_cgo.go）；CGO_ENABLED=0 构建使用桩实现
// （transcode_stub.go），TranscodeToOpus 返回 ErrUnsupported（无外部 ffmpeg 回退）。
package transcode

import "errors"

// ErrUnsupported 表示当前构建未启用内置解码（!cgo 构建）。
var ErrUnsupported = errors.New("transcode: 当前构建未启用内置解码（需要 cgo 构建）")

// MAOP 流常量（cgo/!cgo 构建均可用；app 层用于缓存文件定位、校验与流式服务）。
const (
	// MAOPMagic MAOP 流头部魔数（"MAOP"）。
	MAOPMagic = "MAOP"
	// MAOPHeaderSize MAOP 头部字节数：魔数 + 版本 + 声道数 + 每包时长 ms + 保留。
	MAOPHeaderSize = 8
	// MAOPPacketMs 每个 Opus 包的时长（ms）：libopusenc 固定 20ms 帧。
	MAOPPacketMs = 20
)

// Logf 是可选的日志回调（由应用启动时设置，接入 app.log）；为 nil 时静默。
var Logf func(format string, args ...any)

func logf(format string, args ...any) {
	if Logf != nil {
		Logf(format, args...)
	}
}
