//go:build cgo

package transcode

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"github.com/asticode/go-astiav"
	"github.com/asticode/go-astikit"
)

const (
	// Opus 只工作在 48 kHz。
	opusSampleRate = 48000
	// libopus 编码器仅支持 s16 与 flt（libavcodec/libopusenc.c CODEC_SAMPLEFMTS）；flt 更佳。
	opusSampleFmt = astiav.SampleFormatFlt
	// libopus 默认 frame_duration 20ms → 48kHz 下 960 样本；通用编码器
	// （libavcodec/encode.c）拒绝 nb_samples 超过 frame_size 的帧（EINVAL），
	// 滤镜链必须用 asetnsamples 把帧切到恰好 960 样本。
	opusFrameSize = 960
	// maopPacketMs：libopusenc 固定每帧 20ms，MAOP 流中每个 Opus 包恰好 20ms；
	// 前端据此计算播放位置与 seek（缓存文件按包跳过）。
	maopPacketMs = 20
	// maopHeaderSize：MAOP 流头部字节数（见 writeMAOPHeader 注释）。
	maopHeaderSize = 8
	// mp3FrameSize：libmp3lame（MPEG Layer III）每帧 1152 样本；编码器
	// 拒绝 nb_samples 大于 frame_size 的帧，滤镜链 asetnsamples 必须切到该值。
	mp3FrameSize = 1152
	// libmp3lame 仅支持 s16p/s32p/fltp（不接受交错 flt），故 MP3 路径用 fltp。
	mp3SampleFmt = astiav.SampleFormatFltp
)

// outputFormat 是内置转码的输出编码格式。
type outputFormat int

const (
	// outputMAOP：MAOP 分帧 Opus 流（WebCodecs 播放路径）。
	outputMAOP outputFormat = iota
	// outputMP3：裸 MPEG Layer III 帧流（<audio> 兼容播放路径）。
	outputMP3
)

// MAOP（MusicAssistant Opus）流格式：供 WebCodecs AudioDecoder 直接消费的最小
// 分帧格式，无需 OGG 容器（浏览器端不做容器解复用）：
//
//	头部（8 字节）："MAOP" | version=1 | 声道数 | 每包时长 ms=20 | 保留=0
//	主体：重复 [uint32le 包长度][Opus 包负载]，每包恰好 20ms。
//
// 流内位置 = startMs + 包序号 × 20ms；缓存文件内 seek = 跳过前 N 个包。
// 头部在创建输出文件时立即写入，随后每个编码包写即落盘（.part 文件可被流式播放读取）。

// InProcessAvailable 报告当前构建（cgo）是否可用内置转码。
func InProcessAvailable() bool { return true }

// TranscodeToOpus 把 src 文件的第一条音频流转码为 dst 处的 MAOP/Opus 流
// （48 kHz，目标码率 bitrate 比特/秒，每包固定 20ms）。startMs > 0 时先把输入
// 定位到该时间点（SeekFrame 向后取最近索引点），再按第一解码帧的实际 PTS 用
// atrim 做样本级裁剪，使输出流恰好从 startMs 开始；定位失败则从头解码并用
// atrim 丢弃（仍保证起点正确）。输入格式由内容探测决定，支持：
// flac/dsf/ape/asf(wma)/aiff/mov(m4a)/ogg/wav/mp3（含 DFF 等以受支持格式
// 为内容的文件）。失败时返回错误（不做外部 ffmpeg 回退）。
//
// 并发安全：每次调用独立分配全部 FFmpeg 资源，无包级状态。
func TranscodeToOpus(src, dst string, bitrate int, startMs int64) error {
	return transcodeTo(src, dst, bitrate, startMs, outputMAOP)
}

// TranscodeToMP3 把 src 文件的第一条音频流转码为 dst 处的裸 MP3（MPEG Layer III）
// 帧流（48 kHz，CBR 码率 bitrate 比特/秒，每帧 1152 样本）。startMs > 0 的定位
// 语义与 TranscodeToOpus 完全一致（SeekFrame 定位 + atrim 样本级裁剪）。
// 输出为连续完整 MP3 帧（每帧自带 4 字节帧头与长度信息），无容器封装，
// 浏览器 <audio> 可直接流式播放，服务端 seek = 按帧头解析跳帧。
func TranscodeToMP3(src, dst string, bitrate int, startMs int64) error {
	return transcodeTo(src, dst, bitrate, startMs, outputMP3)
}

func transcodeTo(src, dst string, bitrate int, startMs int64, format outputFormat) error {
	t := &transcoder{closer: astikit.NewCloser(), format: format}
	// 释放顺序：先释放 FFmpeg 资源，再关闭文件（输出直写文件，无 IO 回调引用）。
	defer func() {
		t.closer.Close()
		if t.outFile != nil {
			t.outFile.Close()
		}
	}()

	if err := t.openInput(src); err != nil {
		return fmt.Errorf("transcode: 打开输入失败: %w", err)
	}
	firstFrame, trimSamples, err := t.seekAndPrime(startMs)
	if err != nil {
		return fmt.Errorf("transcode: 定位/预解码失败: %w", err)
	}
	if err := t.openOutput(dst, bitrate); err != nil {
		return fmt.Errorf("transcode: 打开输出失败: %w", err)
	}
	if err := t.initFilter(trimSamples); err != nil {
		return fmt.Errorf("transcode: 初始化滤镜失败: %w", err)
	}
	return t.run(firstFrame)
}

type transcoder struct {
	closer      *astikit.Closer
	inFC        *astiav.FormatContext
	inStream    *astiav.Stream
	decCodec    *astiav.Codec
	decCC       *astiav.CodecContext
	encCodec    *astiav.Codec
	encCC       *astiav.CodecContext
	graph       *astiav.FilterGraph
	buffersrc   *astiav.BuffersrcFilterContext
	buffersink  *astiav.BuffersinkFilterContext
	decFrame    *astiav.Frame
	filterFrame *astiav.Frame
	encPkt      *astiav.Packet
	outFile     *os.File
	// outLayout 编码器目标声道布局（libopus/libmp3lame 均仅支持 mono/stereo；
	// 多声道输入如 5.1 FLAC 需在滤镜链里下混为立体声）。
	outLayout astiav.ChannelLayout
	// format 输出编码格式（MAOP/Opus 或裸 MP3 帧流）。
	format outputFormat
	// sampleRate/frameSize/sampleFmt 编码器采样率、每帧样本数与输入采样格式（过滤镜链）。
	sampleRate int
	frameSize  int
	sampleFmt  astiav.SampleFormat
	// 解码容错统计：跳过坏包后仍完成转码；全部失败才返回错误。
	decodeErrs     int
	firstDecodeErr error
	packetsWritten int
}

func (t *transcoder) openInput(src string) error {
	inFC := astiav.AllocFormatContext()
	if inFC == nil {
		return errors.New("input format context is nil")
	}
	t.inFC = inFC
	t.closer.Add(inFC.Free)

	if err := inFC.OpenInput(src, nil, nil); err != nil {
		return fmt.Errorf("opening input failed: %w", err)
	}
	t.closer.Add(inFC.CloseInput)

	if err := inFC.FindStreamInfo(nil); err != nil {
		return fmt.Errorf("finding stream info failed: %w", err)
	}

	// 找第一条音频流（忽略内嵌封面等视频流）。
	for _, is := range inFC.Streams() {
		if is.CodecParameters().MediaType() != astiav.MediaTypeAudio {
			continue
		}
		t.inStream = is
		break
	}
	if t.inStream == nil {
		return errors.New("no audio stream found")
	}

	decCodec := astiav.FindDecoder(t.inStream.CodecParameters().CodecID())
	if decCodec == nil {
		return fmt.Errorf("decoder not found for codec id %d", t.inStream.CodecParameters().CodecID())
	}
	t.decCodec = decCodec

	decCC := astiav.AllocCodecContext(decCodec)
	if decCC == nil {
		return errors.New("decoder codec context is nil")
	}
	t.decCC = decCC
	t.closer.Add(decCC.Free)

	if err := t.inStream.CodecParameters().ToCodecContext(decCC); err != nil {
		return fmt.Errorf("updating codec context failed: %w", err)
	}
	if err := decCC.Open(decCodec, nil); err != nil {
		return fmt.Errorf("opening decoder failed: %w", err)
	}
	decCC.SetTimeBase(t.inStream.TimeBase())

	decFrame := astiav.AllocFrame()
	if decFrame == nil {
		return errors.New("decoder frame is nil")
	}
	t.decFrame = decFrame
	t.closer.Add(decFrame.Free)
	return nil
}

// seekAndPrime 把输入定位到 startMs（>0 时）并预解码第一条音频帧。
// 返回该帧（滤镜图建好后喂入）与 atrim 应丢弃的样本数。
//
// SeekFrame(Backward|Any) 只定位到目标之前最近的索引点，首帧可能早于目标
// 起点；按首帧实际 PTS 计算丢弃样本数即可样本级对齐。定位失败（无索引的
// 容器）则从头解码，同样用 atrim 丢弃，保证起点仍正确。startMs<=0 时不做
// 定位，首帧 PTS 为 0 → 丢弃 0。空流（目标已过末尾）返回 (nil, 0, nil)。
func (t *transcoder) seekAndPrime(startMs int64) (*astiav.Frame, int64, error) {
	if startMs > 0 {
		tb := t.inStream.TimeBase()
		// 流时基时间戳：目标毫秒 × den / (1000 × num)。
		ts := int64(startMs) * int64(tb.Den()) / (1000 * int64(tb.Num()))
		if err := t.inFC.SeekFrame(t.inStream.Index(), ts, astiav.NewSeekFlags(astiav.SeekFlagBackward, astiav.SeekFlagAny)); err != nil {
			logf("transcode: 定位失败，将从头解码并丢弃: %v", err)
		}
		// 注意：此处不能刷新解码器（SendPacket(nil)）。解码器虽刚打开未喂过包，
		// 但 flush 会使其进入 draining 状态，后续 SendPacket 直接返回 AVERROR_EOF
		// （"sending packet: End of file"），导致一切带 start 的 seek 转码失败。
	}

	pkt := astiav.AllocPacket()
	if pkt == nil {
		return nil, 0, errors.New("packet is nil")
	}
	defer pkt.Unref()
	var firstErr error
	for {
		if err := t.inFC.ReadFrame(pkt); err != nil {
			if errors.Is(err, astiav.ErrEof) {
				if firstErr != nil {
					return nil, 0, firstErr
				}
				return nil, 0, nil
			}
			return nil, 0, fmt.Errorf("reading frame: %w", err)
		}
		if pkt.StreamIndex() != t.inStream.Index() {
			continue
		}
		pkt.RescaleTs(t.inStream.TimeBase(), t.decCC.TimeBase())
		if err := t.decCC.SendPacket(pkt); err != nil {
			// 单个坏包（如修复过的 FLAC 尾部有杂数据）不应中断整首歌：
			// 与 ffmpeg CLI 一致，记录并跳过，继续尝试后续数据包。
			if firstErr == nil {
				firstErr = fmt.Errorf("sending packet: %w", err)
			}
			logf("transcode: 发送数据包失败，跳过该包: %v", err)
			continue
		}
		for {
			err := t.decCC.ReceiveFrame(t.decFrame)
			if errors.Is(err, astiav.ErrEagain) {
				break
			}
			if err != nil {
				if errors.Is(err, astiav.ErrEof) {
					if firstErr != nil {
						return nil, 0, firstErr
					}
					return nil, 0, nil
				}
				if firstErr == nil {
					firstErr = fmt.Errorf("receiving frame: %w", err)
				}
				logf("transcode: 接收帧失败，跳过该包剩余数据: %v", err)
				break
			}
			// 拿到首帧：计算 atrim 丢弃样本数（源采样率域），保留帧引用。
			trim := int64(0)
			pts := t.decFrame.Pts()
			if startMs > 0 && pts >= 0 {
				tb := t.decCC.TimeBase()
				frameSec := float64(pts) * float64(tb.Num()) / float64(tb.Den())
				targetSec := float64(startMs) / 1000
				if targetSec > frameSec {
					trim = int64((targetSec - frameSec) * float64(t.decCC.SampleRate()))
				}
			}
			if trim < 0 {
				trim = 0
			}
			first := astiav.AllocFrame()
			if first == nil {
				return nil, 0, errors.New("frame is nil")
			}
			t.closer.Add(first.Unref)
			if err := first.Ref(t.decFrame); err != nil {
				return nil, 0, fmt.Errorf("referencing frame: %w", err)
			}
			return first, trim, nil
		}
	}
}

func (t *transcoder) openOutput(dst string, bitrate int) error {
	codecID := astiav.CodecIDOpus
	codecName := "opus"
	t.sampleRate = opusSampleRate
	t.frameSize = opusFrameSize
	t.sampleFmt = opusSampleFmt
	if t.format == outputMP3 {
		codecID = astiav.CodecIDMp3
		codecName = "mp3"
		t.frameSize = mp3FrameSize
		t.sampleFmt = mp3SampleFmt
	}
	encCodec := astiav.FindEncoder(codecID)
	if encCodec == nil {
		return fmt.Errorf("%s encoder not found", codecName)
	}
	t.encCodec = encCodec

	encCC := astiav.AllocCodecContext(encCodec)
	if encCC == nil {
		return errors.New("encoder codec context is nil")
	}
	t.encCC = encCC
	t.closer.Add(encCC.Free)

	// 按编码器要求配置：48 kHz、编码器支持的采样格式、目标声道布局、目标码率。
	// libopus/libmp3lame 仅支持单声道与立体声（5.1 等会报 Invalid channel layout）。
	inCh := t.decCC.ChannelLayout().Channels()
	t.outLayout = astiav.ChannelLayoutStereo
	if inCh == 1 {
		t.outLayout = astiav.ChannelLayoutMono
	}
	encCC.SetSampleRate(t.sampleRate)
	encCC.SetSampleFormat(t.sampleFmt)
	encCC.SetChannelLayout(t.outLayout)
	encCC.SetBitRate(int64(bitrate))
	if err := encCC.Open(encCodec, nil); err != nil {
		return fmt.Errorf("opening encoder failed: %w", err)
	}

	f, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("creating output file failed: %w", err)
	}
	t.outFile = f

	if t.format == outputMP3 {
		// 裸 MP3 帧流：无文件头，首帧写出后 .part 文件即非空并可被 <audio> 播放。
		return nil
	}

	// 立即写入 MAOP 头部（版本 1、声道数、每包 20ms），.part 文件随即非空，
	// 便于转码同时流式播放。
	hdr := []byte{'M', 'A', 'O', 'P', 1, byte(encCC.ChannelLayout().Channels()), maopPacketMs, 0}
	if _, err := f.Write(hdr); err != nil {
		return fmt.Errorf("writing header failed: %w", err)
	}
	return nil
}

func (t *transcoder) initFilter(trimSamples int64) error {
	graph := astiav.AllocFilterGraph()
	if graph == nil {
		return errors.New("filter graph is nil")
	}
	t.graph = graph
	t.closer.Add(graph.Free)

	inputs := astiav.AllocFilterInOut()
	if inputs == nil {
		return errors.New("filter inputs is nil")
	}
	t.closer.Add(inputs.Free)
	outputs := astiav.AllocFilterInOut()
	if outputs == nil {
		return errors.New("filter outputs is nil")
	}
	t.closer.Add(outputs.Free)

	// 由解码器参数创建 buffersrc 上下文参数。
	params := astiav.AllocBuffersrcFilterContextParameters()
	defer params.Free()
	params.SetChannelLayout(t.decCC.ChannelLayout())
	params.SetSampleFormat(t.decCC.SampleFormat())
	params.SetSampleRate(t.decCC.SampleRate())
	params.SetTimeBase(t.decCC.TimeBase())

	bsrc := astiav.FindFilterByName("abuffer")
	bsink := astiav.FindFilterByName("abuffersink")
	if bsrc == nil || bsink == nil {
		return errors.New("abuffer/abuffersink filters not available")
	}

	buffersrc, err := graph.NewBuffersrcFilterContext(bsrc, "in")
	if err != nil {
		return fmt.Errorf("creating buffersrc context failed: %w", err)
	}
	t.buffersrc = buffersrc
	buffersink, err := graph.NewBuffersinkFilterContext(bsink, "out")
	if err != nil {
		return fmt.Errorf("creating buffersink context failed: %w", err)
	}
	t.buffersink = buffersink

	if err := buffersrc.SetParameters(params); err != nil {
		return fmt.Errorf("setting buffersrc context parameters failed: %w", err)
	}
	if err := buffersrc.Initialize(nil); err != nil {
		return fmt.Errorf("initializing buffersrc context failed: %w", err)
	}

	outputs.SetName("in")
	outputs.SetFilterContext(buffersrc.FilterContext())
	outputs.SetPadIdx(0)
	outputs.SetNext(nil)

	inputs.SetName("out")
	inputs.SetFilterContext(buffersink.FilterContext())
	inputs.SetPadIdx(0)
	inputs.SetNext(nil)

	// atrim（如有）放在最前：在源采样率域做样本级裁剪（seek 对齐）。
	// 随后重采样到 48 kHz 并强制编码器输入格式；asetnsamples 把帧切到
	// 编码器 frame_size（opus 960 样本；mp3 1152 样本），否则 SendFrame 报 EINVAL。
	content := fmt.Sprintf("aresample=sample_rate=%d,aformat=sample_fmts=%s:channel_layouts=%s,asetnsamples=n=%d",
		t.sampleRate, t.sampleFmt.Name(), t.outLayout.String(), t.frameSize)
	if trimSamples > 0 {
		content = fmt.Sprintf("atrim=start_sample=%d,%s", trimSamples, content)
	}
	if err := graph.Parse(content, inputs, outputs); err != nil {
		return fmt.Errorf("parsing filter graph failed: %w", err)
	}
	if err := graph.Configure(); err != nil {
		return fmt.Errorf("configuring filter graph failed: %w", err)
	}

	filterFrame := astiav.AllocFrame()
	if filterFrame == nil {
		return errors.New("filter frame is nil")
	}
	t.filterFrame = filterFrame
	t.closer.Add(filterFrame.Free)

	encPkt := astiav.AllocPacket()
	if encPkt == nil {
		return errors.New("encoder packet is nil")
	}
	t.encPkt = encPkt
	t.closer.Add(encPkt.Free)
	return nil
}

func (t *transcoder) run(firstFrame *astiav.Frame) error {
	// 喂入预解码的首帧（seek 对齐用；滤镜图此时已建好）。
	if firstFrame != nil {
		if err := t.filterEncodeWriteFrame(firstFrame); err != nil {
			return fmt.Errorf("transcode: 写入首帧失败: %w", err)
		}
	}

	// 中途错误（非 EOF 的解码/编码失败）记录下来，最后返回给调用方。
	// 解码器层面的坏包错误已被跳过（见下），不在此处终结整首歌。
	var midErr error
	pkt := astiav.AllocPacket()
	t.closer.Add(pkt.Free)

	for {
		if stop := func() bool {
			if err := t.inFC.ReadFrame(pkt); err != nil {
				if !errors.Is(err, astiav.ErrEof) && midErr == nil {
					midErr = fmt.Errorf("reading frame: %w", err)
					logf("transcode: 读取帧失败: %v", err)
				}
				return true
			}
			defer pkt.Unref()

			// 只处理音频流（忽略内嵌封面等视频流）。
			if pkt.StreamIndex() != t.inStream.Index() {
				return false
			}
			pkt.RescaleTs(t.inStream.TimeBase(), t.decCC.TimeBase())
			if err := t.decCC.SendPacket(pkt); err != nil {
				// 单个坏包不应中断整首歌：与 ffmpeg CLI 一致，记录并跳过，
				// 继续尝试解码后续数据包（如尾部杂数据导致的 invalid sync code）。
				t.decodeErrs++
				if t.firstDecodeErr == nil {
					t.firstDecodeErr = err
				}
				logf("transcode: 发送数据包失败，跳过该包: %v", err)
				return false
			}

			for {
				if stop := func() bool {
					if err := t.decCC.ReceiveFrame(t.decFrame); err != nil {
						if !errors.Is(err, astiav.ErrEof) && !errors.Is(err, astiav.ErrEagain) {
							t.decodeErrs++
							if t.firstDecodeErr == nil {
								t.firstDecodeErr = err
							}
							logf("transcode: 接收帧失败，跳过该包剩余数据: %v", err)
						}
						return true
					}
					defer t.decFrame.Unref()

					if err := t.filterEncodeWriteFrame(t.decFrame); err != nil {
						if midErr == nil {
							midErr = fmt.Errorf("filter/encode/write: %w", err)
							logf("transcode: 滤镜/编码/写出失败: %v", err)
						}
						return true
					}
					return false
				}(); stop {
					break
				}
			}
			return false
		}(); stop {
			break
		}
	}

	// 尽力刷新解码器、滤镜图与编码器（即使中途有错误）。
	if err := t.flushDecoder(); err != nil && midErr == nil {
		midErr = err
	}
	if err := t.filterEncodeWriteFrame(nil); err != nil && midErr == nil {
		midErr = err
	}
	if err := t.encodeWriteFrame(nil); err != nil && midErr == nil {
		midErr = err
	}
	// 没有任何音频输出且解码全程报错时，把解码错误返回（便于定位）。
	if midErr == nil && t.packetsWritten == 0 && t.decodeErrs > 0 {
		midErr = fmt.Errorf("decoding failed: %w", t.firstDecodeErr)
	}
	return midErr
}

func (t *transcoder) flushDecoder() error {
	if err := t.decCC.SendPacket(nil); err != nil {
		return fmt.Errorf("flushing decoder: %w", err)
	}
	for {
		if err := t.decCC.ReceiveFrame(t.decFrame); err != nil {
			if !errors.Is(err, astiav.ErrEof) && !errors.Is(err, astiav.ErrEagain) {
				logf("transcode: 刷新解码器时接收帧失败（忽略）: %v", err)
			}
			return nil
		}
		if err := t.filterEncodeWriteFrame(t.decFrame); err != nil {
			return err
		}
		t.decFrame.Unref()
	}
}

func (t *transcoder) filterEncodeWriteFrame(f *astiav.Frame) error {
	// 添加帧（nil 帧把 EOF 传播过滤镜图）。
	if err := t.buffersrc.AddFrame(f, astiav.NewBuffersrcFlags(astiav.BuffersrcFlagKeepRef)); err != nil {
		return fmt.Errorf("adding frame to filter: %w", err)
	}
	for {
		if stop, err := func() (bool, error) {
			if err := t.buffersink.GetFrame(t.filterFrame, astiav.NewBuffersinkFlags()); err != nil {
				if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
					return true, nil
				}
				return false, fmt.Errorf("getting frame from filter: %w", err)
			}
			defer t.filterFrame.Unref()

			if err := t.encodeWriteFrame(t.filterFrame); err != nil {
				return false, fmt.Errorf("encoding and writing frame: %w", err)
			}
			return false, nil
		}(); err != nil {
			return err
		} else if stop {
			break
		}
	}
	return nil
}

func (t *transcoder) encodeWriteFrame(f *astiav.Frame) error {
	// 发送帧（nil 帧刷新编码器）。
	if err := t.encCC.SendFrame(f); err != nil {
		return fmt.Errorf("sending frame to encoder: %w", err)
	}
	for {
		if stop, err := func() (bool, error) {
			if err := t.encCC.ReceivePacket(t.encPkt); err != nil {
				if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
					return true, nil
				}
				return false, fmt.Errorf("receiving packet from encoder: %w", err)
			}
			defer t.encPkt.Unref()

			if t.format == outputMP3 {
				// 裸 MP3：每个编码包即一个完整 MPEG 帧（含帧头），顺序直写。
				if _, err := t.outFile.Write(t.encPkt.Data()); err != nil {
					return false, fmt.Errorf("writing packet: %w", err)
				}
			} else if err := writeMAOPPacket(t.outFile, t.encPkt.Data()); err != nil {
				// 写 MAOP 包：uint32le 长度 + 负载（每包固定 20ms）。
				return false, fmt.Errorf("writing packet: %w", err)
			}
			t.packetsWritten++
			return false, nil
		}(); err != nil {
			return err
		} else if stop {
			break
		}
	}
	return nil
}

func writeMAOPPacket(f *os.File, data []byte) error {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(data)))
	if _, err := f.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return nil
}
