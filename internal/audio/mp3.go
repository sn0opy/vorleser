package audio

import (
	"bytes"
	"errors"
	"fmt"
	"image/jpeg"
	"sync"
	"unsafe"

	ffmpeg "github.com/linuxmatters/ffmpeg-statigo"
	"github.com/linuxmatters/ffmpeg-statigo/av"
)

var initFFmpeg = sync.OnceFunc(func() { ffmpeg.AVLogSetLevel(ffmpeg.AVLogError) })

type MP3Writer struct {
	out    *av.Output
	enc    *av.Encoder
	stream *ffmpeg.AVStream
	frame  *ffmpeg.AVFrame

	frameSize int
	pending   []int16
	pts       int64
	closed    bool
}

type Tags map[string]string

func NewMP3Writer(path string, sampleRate, bitrateKbps int, tags Tags, cover []byte) (w *MP3Writer, err error) {
	initFFmpeg()

	name := ffmpeg.ToCStr("libmp3lame")
	codec := ffmpeg.AVCodecFindEncoderByName(name)
	name.Free()
	if codec == nil {
		return nil, errors.New("audio: libmp3lame encoder not available in the linked FFmpeg")
	}

	w = &MP3Writer{}
	self := w // "return nil, err" clears w before this defer runs
	defer func() {
		if err != nil {
			self.Abort()
		}
	}()

	w.enc, err = av.NewEncoder(codec, func(c *ffmpeg.AVCodecContext) {
		c.SetSampleRate(sampleRate)
		c.SetSampleFmt(ffmpeg.AVSampleFmtS16P) // planar == interleaved for mono
		ffmpeg.AVChannelLayoutDefault(c.ChLayout(), 1)
		c.SetBitRate(int64(bitrateKbps) * 1000)
		c.SetTimeBase(ffmpeg.AVMakeQ(1, sampleRate))
	})
	if err != nil {
		return nil, fmt.Errorf("audio: %w", err)
	}
	w.frameSize = w.enc.Raw().FrameSize()
	if w.frameSize <= 0 {
		return nil, errors.New("audio: encoder reported no frame size")
	}
	w.pending = make([]int16, 0, w.frameSize)

	if w.out, err = av.CreateOutput(path); err != nil {
		return nil, fmt.Errorf("audio: %w", err)
	}
	if w.stream, err = w.out.AddStream(w.enc); err != nil {
		return nil, fmt.Errorf("audio: %w", err)
	}
	var coverStream *ffmpeg.AVStream
	if len(cover) > 0 {
		if coverStream, err = addCoverStream(w.out, cover); err != nil {
			return nil, err
		}
	}
	if len(tags) > 0 {
		dict, err := newDict(tags)
		if err != nil {
			return nil, fmt.Errorf("audio: tags: %w", err)
		}
		w.out.Raw().SetMetadata(dict)
	}
	if err = w.out.WriteHeader(); err != nil {
		return nil, fmt.Errorf("audio: %w", err)
	}
	// the muxer holds back all audio until the attached picture has arrived
	if coverStream != nil {
		if err = writeCover(w.out, coverStream, cover); err != nil {
			return nil, err
		}
	}

	w.frame = ffmpeg.AVFrameAlloc()
	if w.frame == nil {
		return nil, errors.New("audio: alloc frame failed")
	}
	w.frame.SetNbSamples(w.frameSize)
	w.frame.SetFormat(int(ffmpeg.AVSampleFmtS16P))
	w.frame.SetSampleRate(sampleRate)
	if _, err = ffmpeg.AVChannelLayoutCopy(w.frame.ChLayout(), w.enc.Raw().ChLayout()); err != nil {
		return nil, fmt.Errorf("audio: %w", err)
	}
	if _, err = ffmpeg.AVFrameGetBuffer(w.frame, 0); err != nil {
		return nil, fmt.Errorf("audio: alloc frame buffer: %w", err)
	}
	return w, nil
}

func addCoverStream(out *av.Output, jpg []byte) (*ffmpeg.AVStream, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpg))
	if err != nil {
		return nil, fmt.Errorf("audio: cover is not a JPEG: %w", err)
	}
	st := ffmpeg.AVFormatNewStream(out.Raw(), nil)
	if st == nil {
		return nil, errors.New("audio: alloc cover stream failed")
	}
	par := st.Codecpar()
	par.SetCodecType(ffmpeg.AVMediaTypeVideo)
	par.SetCodecId(ffmpeg.AVCodecIdMjpeg)
	par.SetWidth(cfg.Width)
	par.SetHeight(cfg.Height)
	st.SetDisposition(ffmpeg.AVDispositionAttachedPic)
	st.SetTimeBase(ffmpeg.AVMakeQ(1, 90000))

	dict, err := newDict(map[string]string{"title": "Cover", "comment": "Cover (front)"})
	if err != nil {
		return nil, fmt.Errorf("audio: cover metadata: %w", err)
	}
	st.SetMetadata(dict)
	return st, nil
}

func newDict(m map[string]string) (*ffmpeg.AVDictionary, error) {
	var dict *ffmpeg.AVDictionary
	for k, v := range m {
		if v == "" {
			continue
		}
		kc, vc := ffmpeg.ToCStr(k), ffmpeg.ToCStr(v)
		_, err := ffmpeg.AVDictSet(&dict, kc, vc, 0)
		kc.Free()
		vc.Free()
		if err != nil {
			ffmpeg.AVDictFree(&dict)
			return nil, fmt.Errorf("set %s: %w", k, err)
		}
	}
	return dict, nil
}

func writeCover(out *av.Output, st *ffmpeg.AVStream, jpeg []byte) error {
	pkt := ffmpeg.AVPacketAlloc()
	if pkt == nil {
		return errors.New("audio: alloc cover packet failed")
	}
	defer ffmpeg.AVPacketFree(&pkt)
	if _, err := ffmpeg.AVNewPacket(pkt, len(jpeg)); err != nil {
		return fmt.Errorf("audio: cover packet: %w", err)
	}
	copy(unsafe.Slice((*byte)(pkt.Data()), len(jpeg)), jpeg)
	pkt.SetStreamIndex(st.Index())
	pkt.SetFlags(ffmpeg.AVPktFlagKey)
	if _, err := ffmpeg.AVWriteFrame(out.Raw(), pkt); err != nil {
		return fmt.Errorf("audio: write cover: %w", err)
	}
	return nil
}

func (w *MP3Writer) Write(samples []int16) error {
	if w.closed {
		return errors.New("audio: writer closed")
	}
	if len(w.pending) > 0 {
		take := min(w.frameSize-len(w.pending), len(samples))
		w.pending = append(w.pending, samples[:take]...)
		samples = samples[take:]
		if len(w.pending) < w.frameSize {
			return nil
		}
		if err := w.encodeFrame(w.pending); err != nil {
			return err
		}
		w.pending = w.pending[:0]
	}
	for len(samples) >= w.frameSize {
		if err := w.encodeFrame(samples[:w.frameSize]); err != nil {
			return err
		}
		samples = samples[w.frameSize:]
	}
	w.pending = append(w.pending, samples...)
	return nil
}

func (w *MP3Writer) Flush() {
	if w.out != nil && w.out.Raw().Pb() != nil {
		ffmpeg.AVIOFlush(w.out.Raw().Pb())
	}
}

func (w *MP3Writer) encodeFrame(samples []int16) error {
	if _, err := ffmpeg.AVFrameMakeWritable(w.frame); err != nil {
		return fmt.Errorf("audio: frame not writable: %w", err)
	}
	dst := unsafe.Slice((*int16)(w.frame.Data().Get(0)), w.frameSize)
	n := copy(dst, samples)
	clear(dst[n:])
	w.frame.SetPts(w.pts)
	w.pts += int64(w.frameSize)
	return w.enc.Encode(w.frame, w.writePacket)
}

func (w *MP3Writer) writePacket(pkt *ffmpeg.AVPacket) error {
	pkt.SetStreamIndex(w.stream.Index())
	ffmpeg.AVPacketRescaleTs(pkt, w.enc.Raw().TimeBase(), w.stream.TimeBase())
	// not the interleaving writer: it would hold audio back waiting for more cover packets
	if _, err := ffmpeg.AVWriteFrame(w.out.Raw(), pkt); err != nil {
		return fmt.Errorf("audio: write packet: %w", err)
	}
	return nil
}

func (w *MP3Writer) Close() error {
	if w.closed {
		return nil
	}
	var err error
	if len(w.pending) > 0 {
		err = w.encodeFrame(w.pending)
		w.pending = nil
	}
	if err == nil {
		err = w.enc.Flush(w.writePacket)
	}
	if err == nil {
		err = w.out.WriteTrailer()
	}
	if cerr := w.free(); err == nil {
		err = cerr
	}
	return err
}

func (w *MP3Writer) Abort() {
	_ = w.free()
}

func (w *MP3Writer) free() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if w.frame != nil {
		ffmpeg.AVFrameFree(&w.frame)
	}
	if w.enc != nil {
		_ = w.enc.Close()
	}
	if w.out != nil {
		return w.out.Close()
	}
	return nil
}
