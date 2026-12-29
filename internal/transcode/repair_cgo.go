//go:build cgo

package transcode

import (
	"errors"
	"fmt"
	"os"

	"github.com/asticode/go-astiav"
	"github.com/asticode/go-astikit"
)

// RepairToFLAC decodes the first audio stream of src and re-encodes it into a
// valid FLAC file at dst. Unlike TranscodeToOpus it preserves the source sample
// rate and channel layout (up to 8 channels; more are downmixed to stereo) and
// does not resample. It is intended for files whose container is broken but
// whose audio stream can still be decoded by FFmpeg.
func RepairToFLAC(src, dst string) error {
	err := repairToFLAC(src, dst)
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

type flacRepairer struct {
	closer      *astikit.Closer
	inFC        *astiav.FormatContext
	inStream    *astiav.Stream
	decCodec    *astiav.Codec
	decCC       *astiav.CodecContext
	decFrame    *astiav.Frame
	graph       *astiav.FilterGraph
	buffersrc   *astiav.BuffersrcFilterContext
	buffersink  *astiav.BuffersinkFilterContext
	filterFrame *astiav.Frame
	encCodec    *astiav.Codec
	encCC       *astiav.CodecContext
	encPkt      *astiav.Packet
	outFC       *astiav.FormatContext
	io          *astiav.IOContext
	outStream   *astiav.Stream
	outLayout   astiav.ChannelLayout
	outFormat   astiav.SampleFormat
	// decodeErrs / packetsWritten mirror TranscodeToOpus: bad packets are skipped,
	// but producing no audio at all is an error.
	decodeErrs      int
	firstDecodeErr  error
	packetsWritten  int
	encodedSamples  int64
}

func repairToFLAC(src, dst string) error {
	t := &flacRepairer{closer: astikit.NewCloser()}
	defer func() {
		if t.io != nil {
			_ = t.io.Close()
		}
		t.closer.Close()
	}()

	if err := t.openInput(src); err != nil {
		return fmt.Errorf("transcode repair: 打开输入失败: %w", err)
	}
	if err := t.openOutput(dst); err != nil {
		return fmt.Errorf("transcode repair: 打开输出失败: %w", err)
	}
	if err := t.initFilter(); err != nil {
		return fmt.Errorf("transcode repair: 初始化滤镜失败: %w", err)
	}
	if err := t.run(); err != nil {
		return err
	}
	return nil
}

func (t *flacRepairer) openInput(src string) error {
	tr := &transcoder{closer: t.closer}
	if err := tr.openInput(src); err != nil {
		return err
	}
	t.inFC = tr.inFC
	t.inStream = tr.inStream
	t.decCodec = tr.decCodec
	t.decCC = tr.decCC
	t.decFrame = tr.decFrame
	return nil
}

func (t *flacRepairer) openOutput(dst string) error {
	of := astiav.FindOutputFormat("flac")
	if of == nil {
		return errors.New("flac muxer not available in this build")
	}
	outFC, err := astiav.AllocOutputFormatContext(of, "flac", dst)
	if err != nil {
		return fmt.Errorf("allocating flac output context failed: %w", err)
	}
	t.outFC = outFC
	t.closer.Add(outFC.Free)

	io, err := astiav.OpenIOContext(dst, astiav.NewIOContextFlags(astiav.IOContextFlagWrite), nil, nil)
	if err != nil {
		return fmt.Errorf("opening output file failed: %w", err)
	}
	t.io = io
	outFC.SetPb(io)

	encCodec := astiav.FindEncoder(astiav.CodecIDFlac)
	if encCodec == nil {
		return errors.New("flac encoder not available in this build")
	}
	t.encCodec = encCodec

	inSR := t.decCC.SampleRate()
	if inSR <= 0 {
		return fmt.Errorf("invalid input sample rate: %d", inSR)
	}
	inCh := t.decCC.ChannelLayout().Channels()
	layout := t.decCC.ChannelLayout()
	if inCh > 8 || inCh <= 0 || !layout.Valid() {
		if inCh == 1 {
			layout = astiav.ChannelLayoutMono
		} else {
			layout = astiav.ChannelLayoutStereo
		}
	}
	t.outLayout = layout

	// FLAC's native encoder accepts s16 and s32. For >16-bit sources s32 keeps
	// up to 24-bit precision; <=16-bit sources are encoded as s16.
	inBytes := t.decCC.SampleFormat().BytesPerSample()
	if inBytes > 2 {
		t.outFormat = astiav.SampleFormatS32
	} else {
		t.outFormat = astiav.SampleFormatS16
	}

	encCC := astiav.AllocCodecContext(encCodec)
	if encCC == nil {
		return errors.New("flac encoder codec context is nil")
	}
	t.encCC = encCC
	t.closer.Add(encCC.Free)

	encCC.SetSampleRate(inSR)
	encCC.SetSampleFormat(t.outFormat)
	encCC.SetChannelLayout(t.outLayout)
	encCC.SetTimeBase(astiav.NewRational(1, inSR))
	if err := encCC.Open(encCodec, nil); err != nil {
		return fmt.Errorf("opening flac encoder failed: %w", err)
	}

	stream := outFC.NewStream(encCodec)
	if stream == nil {
		return errors.New("creating output stream failed")
	}
	t.outStream = stream
	stream.SetTimeBase(astiav.NewRational(1, inSR))
	if err := encCC.ToCodecParameters(stream.CodecParameters()); err != nil {
		return fmt.Errorf("copying encoder parameters failed: %w", err)
	}
	if err := outFC.WriteHeader(nil); err != nil {
		return fmt.Errorf("writing flac header failed: %w", err)
	}
	return nil
}

func (t *flacRepairer) initFilter() error {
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

	sr := t.encCC.SampleRate()
	params := astiav.AllocBuffersrcFilterContextParameters()
	defer params.Free()
	params.SetChannelLayout(t.decCC.ChannelLayout())
	params.SetSampleFormat(t.decCC.SampleFormat())
	params.SetSampleRate(t.decCC.SampleRate())
	params.SetTimeBase(astiav.NewRational(1, sr))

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

	// Only normalize sample format/channel layout; keep sample rate intact.
	// The FLAC encoder requires every non-final frame to be exactly frame_size
	// samples, so re-chunk the stream (without padding the final frame).
	frameSize := t.encCC.FrameSize()
	if frameSize <= 0 {
		frameSize = 4608
	}
	content := fmt.Sprintf("aformat=sample_fmts=%s:channel_layouts=%s,asetnsamples=n=%d:p=0",
		t.outFormat.Name(), t.outLayout.String(), frameSize)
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

func (t *flacRepairer) run() error {
	pkt := astiav.AllocPacket()
	if pkt == nil {
		return errors.New("input packet is nil")
	}
	t.closer.Add(pkt.Free)

	var midErr error
	for {
		if err := t.inFC.ReadFrame(pkt); err != nil {
			if !errors.Is(err, astiav.ErrEof) && midErr == nil {
				midErr = fmt.Errorf("transcode repair: 读取输入帧失败: %w", err)
			}
			break
		}
		if pkt.StreamIndex() != t.inStream.Index() {
			pkt.Unref()
			continue
		}
		pkt.RescaleTs(t.inStream.TimeBase(), t.decCC.TimeBase())
		if err := t.decCC.SendPacket(pkt); err != nil {
			t.decodeErrs++
			if t.firstDecodeErr == nil {
				t.firstDecodeErr = err
			}
			logf("transcode repair: 发送数据包失败，跳过该包: %v", err)
			pkt.Unref()
			continue
		}
		pkt.Unref()

		for {
			err := t.decCC.ReceiveFrame(t.decFrame)
			if errors.Is(err, astiav.ErrEagain) {
				break
			}
			if err != nil {
				if errors.Is(err, astiav.ErrEof) {
					break
				}
				t.decodeErrs++
				if t.firstDecodeErr == nil {
					t.firstDecodeErr = err
				}
				logf("transcode repair: 接收解码帧失败，跳过该包剩余数据: %v", err)
				break
			}
			// Ignore source timestamps and synthesize a clean sample-count PTS.
			t.decFrame.SetPts(t.encodedSamples)
			err = t.filterEncodeWriteFrame(t.decFrame)
			t.decFrame.Unref()
			if err != nil {
				if midErr == nil {
					midErr = fmt.Errorf("transcode repair: 滤镜/编码/写出失败: %w", err)
				}
				break
			}
		}
		if midErr != nil {
			break
		}
	}

	// Flush decoder.
	if midErr == nil {
		if err := t.decCC.SendPacket(nil); err != nil {
			midErr = fmt.Errorf("transcode repair: 刷新解码器失败: %w", err)
		} else {
			for {
				err := t.decCC.ReceiveFrame(t.decFrame)
				if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
					break
				}
				if err != nil {
					t.decodeErrs++
					if t.firstDecodeErr == nil {
						t.firstDecodeErr = err
					}
					break
				}
				t.decFrame.SetPts(t.encodedSamples)
				err = t.filterEncodeWriteFrame(t.decFrame)
				t.decFrame.Unref()
				if err != nil {
					midErr = fmt.Errorf("transcode repair: 刷新阶段滤镜/编码/写出失败: %w", err)
					break
				}
			}
		}
	}
	// Flush filter graph and encoder.
	if midErr == nil {
		if err := t.filterEncodeWriteFrame(nil); err != nil {
			midErr = fmt.Errorf("transcode repair: 刷新滤镜失败: %w", err)
		}
	}
	if midErr == nil {
		if err := t.encodeWriteFrame(nil); err != nil {
			midErr = fmt.Errorf("transcode repair: 刷新编码器失败: %w", err)
		}
	}
	if midErr == nil && t.packetsWritten == 0 && t.decodeErrs > 0 {
		midErr = fmt.Errorf("transcode repair: 解码失败: %w", t.firstDecodeErr)
	}
	if midErr == nil && t.packetsWritten == 0 {
		midErr = errors.New("transcode repair: 输入中没有可解码的音频")
	}
	if midErr != nil {
		return midErr
	}
	if err := t.outFC.WriteTrailer(); err != nil {
		return fmt.Errorf("transcode repair: 写入 flac 结尾失败: %w", err)
	}
	return nil
}

func (t *flacRepairer) filterEncodeWriteFrame(f *astiav.Frame) error {
	if err := t.buffersrc.AddFrame(f, astiav.NewBuffersrcFlags(astiav.BuffersrcFlagKeepRef)); err != nil {
		return fmt.Errorf("adding frame to filter: %w", err)
	}
	for {
		if err := t.buffersink.GetFrame(t.filterFrame, astiav.NewBuffersinkFlags()); err != nil {
			if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
				return nil
			}
			return fmt.Errorf("getting frame from filter: %w", err)
		}
		n := int64(t.filterFrame.NbSamples())
		t.filterFrame.SetPts(t.encodedSamples)
		t.encodedSamples += n
		err := t.encodeWriteFrame(t.filterFrame)
		t.filterFrame.Unref()
		if err != nil {
			return fmt.Errorf("encoding and writing frame: %w", err)
		}
	}
}

func (t *flacRepairer) encodeWriteFrame(f *astiav.Frame) error {
	if err := t.encCC.SendFrame(f); err != nil {
		return fmt.Errorf("sending frame to encoder: %w", err)
	}
	for {
		if err := t.encCC.ReceivePacket(t.encPkt); err != nil {
			if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
				return nil
			}
			return fmt.Errorf("receiving packet from encoder: %w", err)
		}
		t.encPkt.SetStreamIndex(t.outStream.Index())
		t.encPkt.RescaleTs(t.encCC.TimeBase(), t.outStream.TimeBase())
		err := t.outFC.WriteInterleavedFrame(t.encPkt)
		t.encPkt.Unref()
		if err != nil {
			return fmt.Errorf("writing flac packet: %w", err)
		}
		t.packetsWritten++
	}
}
