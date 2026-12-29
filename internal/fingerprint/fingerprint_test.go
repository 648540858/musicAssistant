package fingerprint

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncodeDecodeRawRoundTrip(t *testing.T) {
	raw := []uint32{0, 1, 0xdeadbeef, 0xffffffff, 0x12345678}
	data, err := EncodeRaw(raw)
	if err != nil {
		t.Fatalf("EncodeRaw: %v", err)
	}
	got, err := DecodeRaw(data, len(raw))
	if err != nil {
		t.Fatalf("DecodeRaw: %v", err)
	}
	if len(got) != len(raw) {
		t.Fatalf("len(got)=%d want %d", len(got), len(raw))
	}
	for i := range raw {
		if got[i] != raw[i] {
			t.Fatalf("got[%d]=%#x want %#x", i, got[i], raw[i])
		}
	}
	if _, err := DecodeRaw(data, len(raw)+1); err == nil {
		t.Fatal("expected frame size mismatch error")
	}
	if _, err := DecodeRaw([]byte("not-zlib"), 1); err == nil {
		t.Fatal("expected invalid data error")
	}
}

func TestCompareIdenticalShiftedDifferent(t *testing.T) {
	makeRaw := func(seed uint32, n int) []uint32 {
		out := make([]uint32, n)
		x := seed
		for i := range out {
			x = x*1664525 + 1013904223
			// 清掉少量比特，模拟同一录音的编码差异。
			out[i] = x & 0x7fffffff
		}
		return out
	}
	a := Fingerprint{Algorithm: AlgorithmDefault, Frames: 200, Raw: makeRaw(7, 200)}
	same := Fingerprint{Algorithm: AlgorithmDefault, Frames: 200, Raw: makeRaw(7, 200)}
	if got := Compare(a, same); got < 0.99 {
		t.Fatalf("identical similarity = %v want ~1", got)
	}
	// 平移 40 帧，应仍能匹配。
	shiftedRaw := make([]uint32, 200)
	for i := 40; i < 200; i++ {
		shiftedRaw[i] = a.Raw[i-40]
	}
	shifted := Fingerprint{Algorithm: AlgorithmDefault, Frames: 200, Raw: shiftedRaw}
	if got := Compare(a, shifted); got < 0.99 {
		t.Fatalf("shifted similarity = %v want ~1", got)
	}
	diff := Fingerprint{Algorithm: AlgorithmDefault, Frames: 200, Raw: makeRaw(999, 200)}
	if got := Compare(a, diff); got >= DifferentThreshold {
		t.Fatalf("different similarity = %v want < %v", got, DifferentThreshold)
	}
	if got := Compare(a, Fingerprint{}); got != -1 {
		t.Fatalf("empty similarity = %v want -1", got)
	}
}

func writeTestWAV(t *testing.T, path string, seconds int) {
	t.Helper()
	const sampleRate = 44100
	n := sampleRate * seconds
	var pcm bytes.Buffer
	for i := 0; i < n; i++ {
		tt := float64(i) / sampleRate
		// 变频正弦波，避免静音/单音指纹信息不足。
		freq := 220.0 + 180.0*math.Sin(2*math.Pi*0.7*tt) + 60.0*float64(i%5000)/5000.0
		v := int16(12000 * math.Sin(2*math.Pi*freq*tt))
		_ = binary.Write(&pcm, binary.LittleEndian, v)
	}
	dataSize := pcm.Len()
	var w bytes.Buffer
	w.WriteString("RIFF")
	_ = binary.Write(&w, binary.LittleEndian, uint32(36+dataSize))
	w.WriteString("WAVEfmt ")
	_ = binary.Write(&w, binary.LittleEndian, uint32(16))
	_ = binary.Write(&w, binary.LittleEndian, uint16(1))
	_ = binary.Write(&w, binary.LittleEndian, uint16(1))
	_ = binary.Write(&w, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&w, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&w, binary.LittleEndian, uint16(2))
	_ = binary.Write(&w, binary.LittleEndian, uint16(16))
	w.WriteString("data")
	_ = binary.Write(&w, binary.LittleEndian, uint32(dataSize))
	w.Write(pcm.Bytes())
	if err := os.WriteFile(path, w.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}
}

func TestComputeWAV(t *testing.T) {
	if !Available() {
		t.Skip("chromaprint build not enabled")
	}
	path := filepath.Join(t.TempDir(), "test.wav")
	writeTestWAV(t, path, 8)
	fp, err := Compute(path)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if fp.Frames <= 0 || len(fp.Raw) != fp.Frames {
		t.Fatalf("unexpected fingerprint: frames=%d raw=%d", fp.Frames, len(fp.Raw))
	}
	again, err := Compute(path)
	if err != nil {
		t.Fatalf("Compute again: %v", err)
	}
	if got := Compare(fp, again); got < SameThreshold {
		t.Fatalf("same file similarity = %v want >= %v", got, SameThreshold)
	}
}

func TestEncodeAcoustIDWire(t *testing.T) {
	if !Available() {
		t.Skip("chromaprint build not enabled")
	}
	if got := EncodeAcoustIDWire(nil, AlgorithmDefault); got != "" {
		t.Fatalf("EncodeAcoustIDWire(nil)=%q want empty", got)
	}
	raw := []uint32{1, 0xdeadbeef, 0xffffffff}
	got := EncodeAcoustIDWire(raw, AlgorithmDefault)
	if got == "" {
		t.Fatal("EncodeAcoustIDWire returned empty for non-empty raw")
	}
	if strings.ContainsAny(got, "+/") {
		t.Fatalf("not URL-safe base64: %s", got)
	}
}
