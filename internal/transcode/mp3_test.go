//go:build cgo

package transcode

import (
	"os"
	"path/filepath"
	"testing"
)

// mp3FrameStats 逐帧解析裸 MP3 帧流：返回帧数、每帧样本数、采样率。
// 任何非帧头字节（例如误写的容器头/长度前缀）都会判定为失败（ok=false）。
func mp3FrameStats(data []byte) (frames, samplesPerFrame, sampleRate int, ok bool) {
	off := 0
	for off+4 <= len(data) {
		h := data[off : off+4]
		if h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
			return frames, samplesPerFrame, sampleRate, false
		}
		ver := (h[1] >> 3) & 3
		layer := (h[1] >> 1) & 3
		if ver == 1 || layer != 1 { // 仅接受 Layer III
			return frames, samplesPerFrame, sampleRate, false
		}
		brIdx := int(h[2] >> 4)
		srIdx := int((h[2] >> 2) & 3)
		pad := int((h[2] >> 1) & 1)
		if brIdx == 0 || brIdx == 15 || srIdx == 3 {
			return frames, samplesPerFrame, sampleRate, false
		}
		brTable := []int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320} // MPEG1 Layer III
		srTable := []int{44100, 48000, 32000}
		if ver != 3 {
			return frames, samplesPerFrame, sampleRate, false
		}
		bitrate := brTable[brIdx-1] * 1000
		sr := srTable[srIdx]
		samples := 1152
		length := (samples/8)*bitrate/sr + pad
		if length < 4 || off+length > len(data) {
			return frames, samplesPerFrame, sampleRate, false
		}
		if frames == 0 {
			samplesPerFrame, sampleRate = samples, sr
		}
		off += length
		frames++
	}
	return frames, samplesPerFrame, sampleRate, off == len(data)
}

func transcodeMP3Stats(t *testing.T, src string, startMs int64) (frames, samplesPerFrame, sampleRate int) {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "out.mp3")
	if err := TranscodeToMP3(src, dst, 128000, startMs); err != nil {
		t.Fatalf("TranscodeToMP3(startMs=%d): %v", startMs, err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatalf("TranscodeToMP3(startMs=%d): empty output", startMs)
	}
	frames, samplesPerFrame, sampleRate, ok := mp3FrameStats(data)
	if !ok {
		t.Fatalf("output is not a bare MPEG frame stream: len=%d head=%x", len(data), data[:min(8, len(data))])
	}
	if sampleRate != 48000 {
		t.Errorf("sample rate=%d want 48000", sampleRate)
	}
	if samplesPerFrame != 1152 {
		t.Errorf("samples per frame=%d want 1152", samplesPerFrame)
	}
	return frames, samplesPerFrame, sampleRate
}

// TestTranscodeToMP3FromWAV 验证 WAV → 裸 MP3 帧流：输出为连续合法 MPEG 帧
// （无额外容器头/长度前缀），时长与输入一致（±2 帧）。
func TestTranscodeToMP3FromWAV(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "tone.wav")
	const inRate, inCh, inFrames = 44100, 2, 44100 // 1.0s
	if err := os.WriteFile(src, testWAV(inRate, inCh, inFrames), 0644); err != nil {
		t.Fatal(err)
	}
	frames, spf, sr := transcodeMP3Stats(t, src, 0)
	gotSec := float64(frames*spf) / float64(sr)
	if gotSec < 0.95 || gotSec > 1.10 {
		t.Errorf("duration=%.2fs (%d frames) want ≈1.0s", gotSec, frames)
	}
}

// TestTranscodeToMP3StartOffset 验证 startMs 定位：从 0.5s 起转码，输出时长约 0.5s。
func TestTranscodeToMP3StartOffset(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "tone.wav")
	const inRate, inCh, inFrames = 44100, 2, 88200 // 2.0s
	if err := os.WriteFile(src, testWAV(inRate, inCh, inFrames), 0644); err != nil {
		t.Fatal(err)
	}
	frames, spf, sr := transcodeMP3Stats(t, src, 1500)
	gotSec := float64(frames*spf) / float64(sr)
	if gotSec < 0.40 || gotSec > 0.65 {
		t.Errorf("duration=%.2fs (%d frames) want ≈0.5s", gotSec, frames)
	}
}
