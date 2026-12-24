package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// buildWAV 构造最小合法 WAV（RIFF/WAVE + fmt chunk），供 readAudioSpec 解析。
func buildWAV(sr, ch, bits int) []byte {
	body := make([]byte, 16)
	binary.LittleEndian.PutUint16(body[0:2], 1) // PCM
	binary.LittleEndian.PutUint16(body[2:4], uint16(ch))
	binary.LittleEndian.PutUint32(body[4:8], uint32(sr))
	binary.LittleEndian.PutUint32(body[8:12], uint32(sr*ch*bits/8))
	binary.LittleEndian.PutUint16(body[12:14], uint16(ch*bits/8))
	binary.LittleEndian.PutUint16(body[14:16], uint16(bits))
	out := make([]byte, 0, 44)
	out = append(out, []byte("RIFF")...)
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], 36) // 后续字节数
	out = append(out, sz[:]...)
	out = append(out, []byte("WAVE")...)
	out = append(out, []byte("fmt ")...)
	var csz [4]byte
	binary.LittleEndian.PutUint32(csz[:], 16)
	out = append(out, csz[:]...)
	out = append(out, body...)
	return out
}

// buildFLAC 构造带 STREAMINFO 块的最小 FLAC 文件。
func buildFLAC(sr, ch, bits int) []byte {
	payload := make([]byte, 34)
	// minBlock / maxBlock = 4096
	payload[0], payload[1] = 0x10, 0x00
	payload[2], payload[3] = 0x10, 0x00
	// bit88.. 起：sampleRate(20) channels-1(3) bps0-1(5) bps1-1(5)
	b0 := bits - 1
	payload[11] = byte(sr >> 12)
	payload[12] = byte((sr >> 4) & 0xFF)
	payload[13] = byte((sr&0xF)<<4) | byte((ch-1)<<1) | byte((b0>>4)&1)
	payload[14] = byte((b0&0x0F)<<4) | byte((bits-1)&0x0F)
	// 块头：type=0（STREAMINFO），last=0，长度 34
	hdr := []byte{0x00, 0x00, 0x00, 0x22}
	out := append([]byte("fLaC"), hdr...)
	out = append(out, payload...)
	out = append(out, 0x80, 0x00, 0x00, 0x00, 0x00) // 终止标记块（不影响解析）
	return out
}

// buildDSF 构造带 fmt chunk 的最小 DSF 文件（与 dsfStreamDuration 的块布局一致：
// size 字段为整块长度，numChannels 在 24:28，sampleRate(u32) 在 28:32）。
func buildDSF(rate, numChannels int) []byte {
	hdr := make([]byte, 28)
	copy(hdr[:4], "DSD ")
	binary.LittleEndian.PutUint64(hdr[4:12], 28)
	// hdr[12:20] 文件大小稍后回填；hdr[20:28] fmt 块偏移 = 28
	binary.LittleEndian.PutUint64(hdr[20:28], 28)
	fmtChunk := make([]byte, 52)
	copy(fmtChunk[:4], "fmt ")
	binary.LittleEndian.PutUint64(fmtChunk[4:12], 52) // 整块长度
	binary.LittleEndian.PutUint32(fmtChunk[12:16], 1) // format version
	binary.LittleEndian.PutUint32(fmtChunk[16:20], 0) // format id
	binary.LittleEndian.PutUint32(fmtChunk[20:24], 1) // channel type
	binary.LittleEndian.PutUint32(fmtChunk[24:28], uint32(numChannels))
	binary.LittleEndian.PutUint32(fmtChunk[28:32], uint32(rate))
	binary.LittleEndian.PutUint32(fmtChunk[32:36], 1) // bits per sample
	binary.LittleEndian.PutUint64(fmtChunk[36:44], uint64(rate*60))
	binary.LittleEndian.PutUint32(fmtChunk[44:48], 4096)
	dataChunk := []byte("data")
	dataChunk = append(dataChunk, 0, 0, 0, 0, 0, 0, 0, 12)
	dataChunk = append(dataChunk, []byte("0123456789abcdef")...)
	out := append(hdr, append(fmtChunk, dataChunk...)...)
	binary.LittleEndian.PutUint64(out[12:20], uint64(len(out)))
	return out
}

// buildAIFF 构造带 COMM chunk 的最小 AIFF 文件（采样率用 80 位扩展浮点）。
func buildAIFF(rate float64, ch, bits int, numSamples uint32) []byte {
	// 80-bit 扩展：b[0]=符号+指数高7位，b[1]=指数低8位，b[2:10]=64位尾数。
	// 选指数 e=16383+30，尾数 M = rate*2^33，使 value = M*2^(e-16383-63) = rate。
	e := uint16(16383) + 30 // 变量避免常量溢出检查
	m := uint64(rate * float64(1<<33))
	ext := make([]byte, 10)
	ext[0] = byte(uint16(e) >> 8)
	ext[1] = byte(uint16(e))
	binary.BigEndian.PutUint64(ext[2:10], m)
	out := []byte("FORM")
	var total [4]byte
	binary.BigEndian.PutUint32(total[:], 58) // 12+26+20（近似即可，解析不依赖它）
	out = append(out, total[:]...)
	out = append(out, []byte("AIFF")...)
	out = append(out, []byte("COMM")...)
	var csz [4]byte
	binary.BigEndian.PutUint32(csz[:], 18)
	out = append(out, csz[:]...)
	var chb [2]byte
	binary.BigEndian.PutUint16(chb[:], uint16(ch))
	out = append(out, chb[:]...)
	var ns [4]byte
	binary.BigEndian.PutUint32(ns[:], numSamples)
	out = append(out, ns[:]...)
	var ss [2]byte
	binary.BigEndian.PutUint16(ss[:], uint16(bits))
	out = append(out, ss[:]...)
	out = append(out, ext[:]...)
	// SSND chunk（占位即可，解析只找 COMM）
	out = append(out, []byte("SSND")...)
	var ssz [4]byte
	out = append(out, ssz[:]...)
	return out
}

// buildOGG 构造含 Vorbis identification header 的最小 OGG 字节流。
func buildOGG(sr, ch int) []byte {
	out := []byte("OggS")
	out = append(out, 0, 0, 0, 0, 0, 0, 0, 0) // 页头占位
	out = append(out, 0x01)                   // packetType
	out = append(out, []byte("Vorbis")...)
	var ver [4]byte
	out = append(out, ver[:]...) // version = 0
	out = append(out, byte(ch))
	var rate [4]byte
	binary.LittleEndian.PutUint32(rate[:], uint32(sr))
	out = append(out, rate[:]...)
	out = append(out, 0, 0, 0, 0)
	return out
}

func writeTempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadAudioSpecWAV(t *testing.T) {
	p := writeTempFile(t, "a.wav", buildWAV(44100, 2, 16))
	spec, ok := readAudioSpec(p)
	if !ok {
		t.Fatal("wav spec should parse")
	}
	if spec.SampleRate != 44100 || spec.BitDepth != 16 || spec.Channels != 2 {
		t.Errorf("wav spec=%+v want 44100/16/2", spec)
	}
}

func TestReadAudioSpecFLAC(t *testing.T) {
	for _, tc := range []struct{ sr, ch, bits int }{
		{44100, 2, 16}, {96000, 2, 24}, {192000, 2, 32}, {48000, 1, 24},
	} {
		p := writeTempFile(t, "a.flac", buildFLAC(tc.sr, tc.ch, tc.bits))
		spec, ok := readAudioSpec(p)
		if !ok {
			t.Fatalf("flac %d/%d/%d should parse", tc.sr, tc.ch, tc.bits)
		}
		if spec.SampleRate != tc.sr || spec.BitDepth != tc.bits || spec.Channels != tc.ch {
			t.Errorf("flac %+v got %+v", tc, spec)
		}
	}
}

func TestReadAudioSpecDSF(t *testing.T) {
	p := writeTempFile(t, "a.dsf", buildDSF(2822400, 2))
	spec, ok := readAudioSpec(p)
	if !ok {
		t.Fatal("dsf spec should parse")
	}
	if spec.SampleRate != 2822400 || spec.Channels != 2 {
		t.Errorf("dsf spec=%+v", spec)
	}
}

func TestReadAudioSpecAIFF(t *testing.T) {
	p := writeTempFile(t, "a.aiff", buildAIFF(44100, 2, 16, 44100))
	spec, ok := readAudioSpec(p)
	if !ok {
		t.Fatal("aiff spec should parse")
	}
	if spec.SampleRate != 44100 || spec.BitDepth != 16 || spec.Channels != 2 {
		t.Errorf("aiff spec=%+v", spec)
	}
}

func TestReadAudioSpecOGG(t *testing.T) {
	p := writeTempFile(t, "a.ogg", buildOGG(44100, 2))
	spec, ok := readAudioSpec(p)
	if !ok {
		t.Fatal("ogg spec should parse")
	}
	if spec.SampleRate != 44100 || spec.Channels != 2 {
		t.Errorf("ogg spec=%+v", spec)
	}
}

func TestReadAudioSpecMP3(t *testing.T) {
	// ID3v2 头（10 字节，内容为空）+ MPEG1 Layer3 128kbps 44.1kHz 帧头。
	data := []byte{'I', 'D', '3', 0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	data = append(data, 0xFF, 0xFB, 0x48, 0x00) // b2: brIdx=9(128k), srIdx=0(44100)
	// 补齐到 4KB，满足解析器的最小探测长度。
	for len(data) < 4096 {
		data = append(data, 0)
	}
	p := writeTempFile(t, "a.mp3", data)
	spec, ok := readAudioSpec(p)
	if !ok {
		t.Fatal("mp3 spec should parse")
	}
	if spec.SampleRate != 44100 {
		t.Errorf("mp3 spec=%+v want 44100", spec)
	}
	if spec.Channels != 2 { // byte3=0x00 → mode=0 → stereo
		t.Errorf("mp3 channels=%d want 2", spec.Channels)
	}
}

func TestReadAudioSpecCorrupt(t *testing.T) {
	cases := []string{"short.wav", "rand.flac", "empty.dsf", "junk.mp3", "nil.ogg"}
	for _, name := range cases {
		p := writeTempFile(t, name, []byte("RIFF\x00\x00garbage..."))
		_, ok := readAudioSpec(p)
		if ok {
			t.Errorf("%s: corrupt file should not parse", name)
		}
	}
	// 空文件
	p := writeTempFile(t, "empty.wav", []byte{})
	if _, ok := readAudioSpec(p); ok {
		t.Error("empty file should not parse")
	}
}

func TestReadAudioSpecUnsupportedFormat(t *testing.T) {
	p := writeTempFile(t, "x.txt", []byte("hello"))
	if _, ok := readAudioSpec(p); ok {
		t.Error("txt should not be treated as audio")
	}
	p2 := writeTempFile(t, "x.m4a", []byte{0, 1, 2, 3})
	if _, ok := readAudioSpec(p2); ok {
		t.Error("m4a not supported by readAudioSpec")
	}
}

func TestDerivedBitrateKbps(t *testing.T) {
	s := Song{Size: 30_000_000, Duration: 300} // ≈ 800 kbps
	if got := derivedBitrateKbps(s); got != 800 {
		t.Errorf("bitrate=%d want 800", got)
	}
	s2 := Song{Size: 30_000_000, Duration: 0} // 时长未知
	if got := derivedBitrateKbps(s2); got != 0 {
		t.Errorf("bitrate w/ unknown duration=%d want 0", got)
	}
	s3 := Song{} // 全零
	if got := derivedBitrateKbps(s3); got != 0 {
		t.Errorf("bitrate empty=%d want 0", got)
	}
}
