// Package fingerprint calculates and compares audio fingerprints using
// Chromaprint (AcoustID) raw fingerprints.  The actual DSP lives in
// libchromaprint; Go only handles cache encoding, scheduling and a small
// sliding-window BER comparison of the raw uint32 fingerprint.
package fingerprint

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
)

const (
	// Version is incremented whenever the cache representation changes.
	Version = 1
	// SampleRate is the rate fed to Chromaprint.
	SampleRate = 11025
	// MaxDurationSeconds limits work on very long files.
	MaxDurationSeconds = 600
	// AlgorithmDefault is CHROMAPRINT_ALGORITHM_DEFAULT (TEST2, enum value 1).
	AlgorithmDefault = 1

	// SamePDFT / DifferentPDFT thresholds for raw fingerprint similarity.
	SameThreshold      = 0.80
	DifferentThreshold = 0.68
)

var (
	// ErrUnavailable indicates this build has no Chromaprint support.
	ErrUnavailable = errors.New("fingerprint: 当前构建未启用 Chromaprint（需要 cgo 且启用 chromaprint tag）")
	// ErrInvalid indicates malformed encoded fingerprint data.
	ErrInvalid = errors.New("fingerprint: 无效的指纹数据")
)

// Fingerprint is a Chromaprint raw uint32 fingerprint.
type Fingerprint struct {
	Algorithm int
	Frames    int
	Raw       []uint32
	Duration  float64
}

// EncodeRaw compresses raw uint32 values as little-endian bytes with zlib.
func EncodeRaw(raw []uint32) ([]byte, error) {
	buf := make([]byte, 4*len(raw))
	for i, v := range raw {
		binary.LittleEndian.PutUint32(buf[4*i:], v)
	}
	var out bytes.Buffer
	zw := zlib.NewWriter(&out)
	if _, err := zw.Write(buf); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// DecodeRaw decodes a zlib-compressed raw uint32 blob.
func DecodeRaw(data []byte, frames int) ([]uint32, error) {
	if frames < 0 {
		return nil, ErrInvalid
	}
	if len(data) == 0 {
		if frames == 0 {
			return nil, nil
		}
		return nil, ErrInvalid
	}
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	defer zr.Close()
	buf, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(buf) != frames*4 {
		return nil, fmt.Errorf("%w: frame size mismatch", ErrInvalid)
	}
	raw := make([]uint32, frames)
	for i := range raw {
		raw[i] = binary.LittleEndian.Uint32(buf[4*i:])
	}
	return raw, nil
}

// EncodeAcoustIDWire 在 chromaprint.go / fingerprint_stub.go 中提供：
// 将原始指纹编码为 AcoustID 服务接受的压缩 base64（URL-safe）格式。

// Compare returns the best similarity in [0,1] over shifts of ±128 frames.
// It returns -1 when the fingerprints are empty/incompatible.
func Compare(a, b Fingerprint) float64 {
	if a.Algorithm != b.Algorithm || len(a.Raw) == 0 || len(b.Raw) == 0 {
		return -1
	}
	la, lb := len(a.Raw), len(b.Raw)
	minLen := la
	if lb < minLen {
		minLen = lb
	}
	minOverlap := minLen / 2
	if minOverlap < 30 {
		minOverlap = 30
	}
	best := -1.0
	const maxShift = 128
	for shift := -maxShift; shift <= maxShift; shift++ {
		// Compare a[i] with b[i+shift].
		start := 0
		if shift < 0 {
			start = -shift
		}
		end := la
		if lb-shift < end {
			end = lb - shift
		}
		overlap := end - start
		if overlap <= 0 || overlap < minOverlap {
			continue
		}
		diffBits := 0
		for i := start; i < end; i++ {
			diffBits += bits.OnesCount32(a.Raw[i] ^ b.Raw[i+shift])
		}
		sim := 1.0 - float64(diffBits)/float64(32*overlap)
		if sim > best {
			best = sim
		}
	}
	return best
}
