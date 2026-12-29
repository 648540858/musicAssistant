//go:build cgo && chromaprint

package fingerprint

/*
#cgo CFLAGS: -I${SRCDIR}
#cgo LDFLAGS: -lchromaprint -Wl,-Bstatic -lstdc++ -Wl,-Bdynamic -lm
#include <stdint.h>
#include <stdlib.h>
#include "chromaprint.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"

	"github.com/asticode/go-astiav"
	"github.com/asticode/go-astikit"
)

// Available reports whether Chromaprint support is compiled in.
func Available() bool { return true }

// Compute decodes the first audio stream of path and returns its Chromaprint
// raw fingerprint (first 10 minutes, 11025 Hz mono).
func Compute(path string) (Fingerprint, error) {
	if path == "" {
		return Fingerprint{}, errors.New("fingerprint: empty path")
	}
	closer := astikit.NewCloser()
	defer closer.Close()

	// ---- open input and decoder ----
	inFC := astiav.AllocFormatContext()
	if inFC == nil {
		return Fingerprint{}, errors.New("fingerprint: input format context is nil")
	}
	closer.Add(inFC.Free)
	if err := inFC.OpenInput(path, nil, nil); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: opening input: %w", err)
	}
	closer.Add(inFC.CloseInput)
	if err := inFC.FindStreamInfo(nil); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: finding stream info: %w", err)
	}
	var inStream *astiav.Stream
	for _, is := range inFC.Streams() {
		if is.CodecParameters().MediaType() == astiav.MediaTypeAudio {
			inStream = is
			break
		}
	}
	if inStream == nil {
		return Fingerprint{}, errors.New("fingerprint: no audio stream")
	}
	decCodec := astiav.FindDecoder(inStream.CodecParameters().CodecID())
	if decCodec == nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: decoder not found for codec id %d", inStream.CodecParameters().CodecID())
	}
	decCC := astiav.AllocCodecContext(decCodec)
	if decCC == nil {
		return Fingerprint{}, errors.New("fingerprint: decoder context is nil")
	}
	closer.Add(decCC.Free)
	if err := inStream.CodecParameters().ToCodecContext(decCC); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: updating decoder context: %w", err)
	}
	if err := decCC.Open(decCodec, nil); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: opening decoder: %w", err)
	}
	decCC.SetTimeBase(inStream.TimeBase())

	// ---- filter graph: resample to 11025 Hz mono s16 ----
	graph := astiav.AllocFilterGraph()
	if graph == nil {
		return Fingerprint{}, errors.New("fingerprint: filter graph is nil")
	}
	closer.Add(graph.Free)
	inputs := astiav.AllocFilterInOut()
	if inputs == nil {
		return Fingerprint{}, errors.New("fingerprint: filter inputs is nil")
	}
	closer.Add(inputs.Free)
	outputs := astiav.AllocFilterInOut()
	if outputs == nil {
		return Fingerprint{}, errors.New("fingerprint: filter outputs is nil")
	}
	closer.Add(outputs.Free)

	params := astiav.AllocBuffersrcFilterContextParameters()
	if params == nil {
		return Fingerprint{}, errors.New("fingerprint: buffersrc params is nil")
	}
	defer params.Free()
	params.SetChannelLayout(decCC.ChannelLayout())
	params.SetSampleFormat(decCC.SampleFormat())
	params.SetSampleRate(decCC.SampleRate())
	params.SetTimeBase(decCC.TimeBase())

	bsrc := astiav.FindFilterByName("abuffer")
	bsink := astiav.FindFilterByName("abuffersink")
	if bsrc == nil || bsink == nil {
		return Fingerprint{}, errors.New("fingerprint: abuffer/abuffersink unavailable")
	}
	buffersrc, err := graph.NewBuffersrcFilterContext(bsrc, "in")
	if err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: creating buffersrc: %w", err)
	}
	buffersink, err := graph.NewBuffersinkFilterContext(bsink, "out")
	if err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: creating buffersink: %w", err)
	}
	if err := buffersrc.SetParameters(params); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: setting buffersrc params: %w", err)
	}
	if err := buffersrc.Initialize(nil); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: initializing buffersrc: %w", err)
	}
	outputs.SetName("in")
	outputs.SetFilterContext(buffersrc.FilterContext())
	outputs.SetPadIdx(0)
	outputs.SetNext(nil)
	inputs.SetName("out")
	inputs.SetFilterContext(buffersink.FilterContext())
	inputs.SetPadIdx(0)
	inputs.SetNext(nil)
	if err := graph.Parse(fmt.Sprintf("aresample=sample_rate=%d,aformat=sample_fmts=s16:channel_layouts=mono", SampleRate), inputs, outputs); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: parsing filter graph: %w", err)
	}
	if err := graph.Configure(); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: configuring filter graph: %w", err)
	}

	// ---- chromaprint context ----
	cp := C.chromaprint_new(C.CHROMAPRINT_ALGORITHM_DEFAULT)
	if cp == nil {
		return Fingerprint{}, errors.New("fingerprint: chromaprint_new failed")
	}
	defer C.chromaprint_free(cp)
	if C.chromaprint_start(cp, C.int(SampleRate), 1) == 0 {
		return Fingerprint{}, errors.New("fingerprint: chromaprint_start failed")
	}

	maxSamples := MaxDurationSeconds * SampleRate
	fedSamples := 0
	feedFrame := func(f *astiav.Frame) error {
		if err := buffersrc.AddFrame(f, astiav.NewBuffersrcFlags(astiav.BuffersrcFlagKeepRef)); err != nil {
			return fmt.Errorf("fingerprint: adding frame to filter: %w", err)
		}
		for {
			out := astiav.AllocFrame()
			if out == nil {
				return errors.New("fingerprint: output frame is nil")
			}
			err := buffersink.GetFrame(out, astiav.NewBuffersinkFlags())
			if err != nil {
				out.Free()
				if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
					return nil
				}
				return fmt.Errorf("fingerprint: getting frame from filter: %w", err)
			}
			bufSize, err := out.SamplesBufferSize(1)
			if err != nil {
				out.Unref()
				out.Free()
				return fmt.Errorf("fingerprint: samples buffer size: %w", err)
			}
			if bufSize > 0 {
				buf := make([]byte, bufSize)
				if _, err := out.SamplesCopyToBuffer(buf, 1); err != nil {
					out.Unref()
					out.Free()
					return fmt.Errorf("fingerprint: copy samples: %w", err)
				}
				n := out.NbSamples()
				if remain := maxSamples - fedSamples; n > remain {
					n = remain
				}
				if n > 0 {
					if C.chromaprint_feed(cp, (*C.int16_t)(unsafe.Pointer(&buf[0])), C.int(n)) == 0 {
						out.Unref()
						out.Free()
						return errors.New("fingerprint: chromaprint_feed failed")
					}
					fedSamples += n
				}
			}
			out.Unref()
			out.Free()
			if fedSamples >= maxSamples {
				return nil
			}
		}
	}

	decFrame := astiav.AllocFrame()
	if decFrame == nil {
		return Fingerprint{}, errors.New("fingerprint: decoder frame is nil")
	}
	closer.Add(decFrame.Free)
	pkt := astiav.AllocPacket()
	if pkt == nil {
		return Fingerprint{}, errors.New("fingerprint: packet is nil")
	}
	closer.Add(pkt.Free)

	decErrors := 0
	var firstDecodeErr error
	processDecoder := func() (bool, error) {
		for {
			err := decCC.ReceiveFrame(decFrame)
			if errors.Is(err, astiav.ErrEagain) {
				return false, nil
			}
			if err != nil {
				if errors.Is(err, astiav.ErrEof) {
					return true, nil
				}
				decErrors++
				if firstDecodeErr == nil {
					firstDecodeErr = err
				}
				return false, nil
			}
			err = feedFrame(decFrame)
			decFrame.Unref()
			if err != nil {
				return false, err
			}
			if fedSamples >= maxSamples {
				return true, nil
			}
		}
	}

	for fedSamples < maxSamples {
		if err := inFC.ReadFrame(pkt); err != nil {
			if errors.Is(err, astiav.ErrEof) {
				break
			}
			return Fingerprint{}, fmt.Errorf("fingerprint: reading frame: %w", err)
		}
		if pkt.StreamIndex() != inStream.Index() {
			pkt.Unref()
			continue
		}
		pkt.RescaleTs(inStream.TimeBase(), decCC.TimeBase())
		err := decCC.SendPacket(pkt)
		pkt.Unref()
		if err != nil {
			decErrors++
			if firstDecodeErr == nil {
				firstDecodeErr = err
			}
			continue
		}
		done, err := processDecoder()
		if err != nil {
			return Fingerprint{}, err
		}
		if done {
			break
		}
	}

	// Flush the decoder and filter graph.
	if fedSamples < maxSamples {
		if err := decCC.SendPacket(nil); err == nil {
			for {
				err := decCC.ReceiveFrame(decFrame)
				if err != nil {
					break
				}
				err = feedFrame(decFrame)
				decFrame.Unref()
				if err != nil {
					return Fingerprint{}, err
				}
				if fedSamples >= maxSamples {
					break
				}
			}
		}
		if err := feedFrame(nil); err != nil {
			return Fingerprint{}, err
		}
	}

	if fedSamples == 0 {
		if firstDecodeErr != nil {
			return Fingerprint{}, fmt.Errorf("fingerprint: decoding failed: %w", firstDecodeErr)
		}
		return Fingerprint{}, errors.New("fingerprint: no audio samples decoded")
	}
	if C.chromaprint_finish(cp) == 0 {
		return Fingerprint{}, errors.New("fingerprint: chromaprint_finish failed")
	}
	var cRaw *C.uint32_t
	var cSize C.int
	if C.chromaprint_get_raw_fingerprint(cp, &cRaw, &cSize) == 0 || cRaw == nil || cSize <= 0 {
		return Fingerprint{}, errors.New("fingerprint: empty raw fingerprint")
	}
	defer C.chromaprint_dealloc(unsafe.Pointer(cRaw))
	n := int(cSize)
	raw := make([]uint32, n)
	src := unsafe.Slice((*uint32)(unsafe.Pointer(cRaw)), n)
	copy(raw, src)
	return Fingerprint{
		Algorithm: AlgorithmDefault,
		Frames:    n,
		Raw:       raw,
		Duration:  float64(fedSamples) / float64(SampleRate),
	}, nil
}

// EncodeAcoustIDWire 使用 libchromaprint 的 chromaprint_encode_fingerprint
// 将原始指纹编码为 AcoustID 服务接受的压缩 base64（URL-safe）格式；
// 失败或 raw 为空时返回空串。
func EncodeAcoustIDWire(raw []uint32, algorithm int) string {
	if len(raw) == 0 {
		return ""
	}
	var cEncoded *C.char
	var cSize C.int
	if C.chromaprint_encode_fingerprint((*C.uint32_t)(unsafe.Pointer(&raw[0])), C.int(len(raw)), C.int(algorithm), &cEncoded, &cSize, 1) == 0 || cEncoded == nil {
		return ""
	}
	defer C.chromaprint_dealloc(unsafe.Pointer(cEncoded))
	return C.GoString(cEncoded)
}
