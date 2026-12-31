//go:build !cgo

package transcode

// InProcessAvailable 报告当前构建是否可用内置转码。
// !cgo 构建不可用（go-astiav 依赖 cgo 与 FFmpeg 静态库）。
func InProcessAvailable() bool { return false }

// TranscodeToOpus 在 !cgo 构建中始终返回 ErrUnsupported。
func TranscodeToOpus(src, dst string, bitrate int, startMs int64) error {
	return ErrUnsupported
}

// TranscodeToMP3 在 !cgo 构建中始终返回 ErrUnsupported。
func TranscodeToMP3(src, dst string, bitrate int, startMs int64) error {
	return ErrUnsupported
}
