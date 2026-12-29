//go:build cgo

package transcode

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// testWAV builds a minimal valid 16-bit stereo PCM WAV with a short sine tone.
func testWAV(sampleRate, channels, frames int) []byte {
	dataSize := frames * channels * 2
	buf := &bytes.Buffer{}
	buf.WriteString("RIFF")
	_ = binary.Write(buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(buf, binary.LittleEndian, uint16(channels))
	_ = binary.Write(buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(buf, binary.LittleEndian, uint32(sampleRate*channels*2))
	_ = binary.Write(buf, binary.LittleEndian, uint16(channels*2))
	_ = binary.Write(buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(buf, binary.LittleEndian, uint32(dataSize))
	for i := 0; i < frames; i++ {
		v := int16(12000 * math.Sin(2*math.Pi*440*float64(i)/float64(sampleRate)))
		for c := 0; c < channels; c++ {
			_ = binary.Write(buf, binary.LittleEndian, v)
		}
	}
	return buf.Bytes()
}

func TestRepairToFLACFromWAV(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "broken.flac")
	if err := os.WriteFile(src, testWAV(44100, 2, 4410), 0644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "repaired.flac")
	if err := RepairToFLAC(src, dst); err != nil {
		t.Fatalf("RepairToFLAC: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 42 || string(data[:4]) != "fLaC" {
		t.Fatalf("output is not FLAC: len=%d head=%q", len(data), data[:min(4, len(data))])
	}

	// The output must itself be decodable/repairable, proving the encoded
	// stream is valid rather than merely having a FLAC signature.
	again := filepath.Join(dir, "again.flac")
	if err := RepairToFLAC(dst, again); err != nil {
		t.Fatalf("repair of generated FLAC failed: %v", err)
	}
	if st, err := os.Stat(again); err != nil || st.Size() < 42 {
		t.Fatalf("second output invalid: %v size=%v", err, st)
	}
}

func TestRepairToFLACRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "garbage.flac")
	if err := os.WriteFile(src, bytes.Repeat([]byte{0xA5}, 4096), 0644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "out.flac")
	if err := RepairToFLAC(src, dst); err == nil {
		t.Fatal("expected error for undecodable input")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("failed repair should remove partial output, stat err=%v", err)
	}
}
