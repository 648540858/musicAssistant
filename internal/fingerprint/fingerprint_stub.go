//go:build !cgo || !chromaprint

package fingerprint

import (
	"encoding/base64"
	"encoding/binary"
)

// Available reports whether Chromaprint support is compiled in.
func Available() bool { return false }

// Compute returns ErrUnavailable in builds without Chromaprint.
func Compute(path string) (Fingerprint, error) {
	return Fingerprint{}, ErrUnavailable
}

// EncodeAcoustIDWire 在无 Chromaprint 的构建中回退到旧的纯 Go 编码
// （uint32 帧数 + 原始帧的小端 base64）。该格式不被 AcoustID 服务接受，
// 仅用于测试流程；真实在线识别需要 cgo 构建（见 chromaprint.go）。
func EncodeAcoustIDWire(raw []uint32, algorithm int) string {
	if len(raw) == 0 {
		return ""
	}
	buf := make([]byte, 4+4*len(raw))
	binary.LittleEndian.PutUint32(buf[0:], uint32(len(raw)))
	for i, v := range raw {
		binary.LittleEndian.PutUint32(buf[4+4*i:], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}
